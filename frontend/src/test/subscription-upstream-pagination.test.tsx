import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';

import type { PoolState } from '@/schemas/outboundPool';
import { chooseSelectOption } from './test-utils';
import SubscriptionOutbounds from '@/pages/xray/outbounds/SubscriptionOutbounds';
import OutboundUpstreamSelect, {
  upstreamChoices,
} from '@/pages/xray/outbounds/OutboundUpstreamSelect';

const tags = Array.from({ length: 2000 }, (_, i) => `node-${i + 1}`);
const rows = tags.map((tag) => ({ tag, protocol: 'socks' }));
const pool = { name: 'Taipei', tag: 'xui-pool-1' };
const choices = upstreamChoices([...tags, pool.tag], { 'node-2000': 'sub:3:stable' }, [pool]);

describe('large subscription upstream lists', () => {
  it.each([true, false])(
    'mounts one page and retains absolute row numbers when mobile=%s',
    (isMobile) => {
      const props = {
        isMobile,
        subscriptionOutbounds: rows,
        outboundsTraffic: [],
        subscriptionTestStates: {},
        testMode: 'tcp' as const,
        onTestSubscription: vi.fn(),
        upstreamSelect: (tag: string) => <button aria-label={`Choose ${tag}`} />,
      };
      const view = render(<SubscriptionOutbounds {...props} />);
      const visible = () => screen.getAllByRole('button', { name: /^Choose / });
      expect(visible()).toHaveLength(20);
      fireEvent.click(view.container.querySelector('.ant-pagination-next button')!);
      expect(visible()).toHaveLength(20);
      expect(visible()[0].getAttribute('aria-label')).toBe('Choose node-21');
      expect(view.container.querySelector(isMobile ? '.card-num' : '.row-index')?.textContent).toBe(
        '21',
      );
      view.rerender(<SubscriptionOutbounds {...props} subscriptionOutbounds={rows.slice(0, 2)} />);
      expect(visible()).toHaveLength(2);
      expect(visible()[0].getAttribute('aria-label')).toBe('Choose node-1');
    },
  );

  it.each([true, false])(
    'filters the whole list by subscription and latest completed check when mobile=%s',
    (isMobile) => {
      const items = rows.slice(0, 43);
      const probe = (
        tag: string,
        healthy: boolean,
        checkedAt: number,
      ): PoolState['health'][string] => ({
        tag,
        healthy,
        checkedAt,
        delayMs: 12,
        stability: 1,
        jitterMs: 0,
        loadBps: 0,
        ipv4: '',
        ipv6: '',
        country: '',
        geoUpdatedAt: 0,
        sampleCount: 1,
      });
      const poolState = {
        nodes: items.map((item, i) => ({ ...item, subscriptionId: i < 22 ? 1 : i < 42 ? 2 : 3 })),
        subscriptions: [
          { id: 1, remark: 'Feed' },
          { id: 2, remark: 'Feed' },
          { id: 3, remark: '' },
        ],
        health: {
          'node-23': probe('node-23', true, 100),
          'node-25': probe('node-25', false, 100),
          'node-26': probe('node-26', false, 300),
          'node-27': probe('node-27', false, 0),
          'node-43': probe('node-43', false, 100),
        },
      };
      const props = {
        isMobile,
        subscriptionOutbounds: items,
        poolState,
        outboundsTraffic: [],
        subscriptionTestStates: {
          'node-23': { result: { success: false }, checkedAt: 200, testing: true },
          'node-25': { result: { success: true, delay: 10 }, checkedAt: 200 },
          'node-26': { result: { success: true, delay: 10 }, checkedAt: 200 },
        },
        testMode: 'tcp' as const,
        onTestSubscription: vi.fn(),
        upstreamSelect: (tag: string) => <button aria-label={`Choose ${tag}`} />,
      };
      const view = render(<SubscriptionOutbounds {...props} />);
      const visibleNodes = () =>
        screen
          .queryAllByRole('button', { name: /^Choose / })
          .map((b) => b.getAttribute('aria-label'));
      const select = screen.getByRole('combobox', { name: 'Subscription source' });
      const hide = screen.getByRole('checkbox', { name: 'Hide failed nodes' });
      fireEvent.click(view.container.querySelector('.ant-pagination-next button')!);
      chooseSelectOption(select.id, 'Feed (#2)');
      expect(visibleNodes()).toEqual(tags.slice(22, 42).map((tag) => `Choose ${tag}`));
      fireEvent.click(hide);
      expect(visibleNodes()).toEqual(
        tags
          .slice(22, 42)
          .filter((tag) => !['node-23', 'node-26'].includes(tag))
          .map((tag) => `Choose ${tag}`),
      );
      chooseSelectOption(select.id, '#3');
      expect(screen.getByText('No nodes match these filters.')).toBeTruthy();
      expect(visibleNodes()).toEqual([]);
      view.rerender(
        <SubscriptionOutbounds
          {...props}
          poolState={{
            ...poolState,
            health: { ...poolState.health, 'node-43': probe('node-43', true, 400) },
          }}
        />,
      );
      expect(visibleNodes()).toEqual(['Choose node-43']);
      view.rerender(
        <SubscriptionOutbounds
          {...props}
          subscriptionOutbounds={items.slice(0, 42)}
          poolState={{ ...poolState, subscriptions: poolState.subscriptions.slice(0, 2) }}
        />,
      );
      expect(visibleNodes()[0]).toBe('Choose node-1');
      expect(select.closest('.ant-select')?.textContent).toContain('All subscriptions');
    },
  );

  it('loads the searchable choices on open and sends the original pool tag', async () => {
    const all = vi.spyOn(choices, 'values');
    const onChange = vi.fn();
    const view = render(
      <OutboundUpstreamSelect
        tag="node-1"
        current="sub:3:stable"
        choices={choices}
        onChange={onChange}
      />,
    );
    expect(view.container.textContent).toContain('node-2000');
    expect(all).not.toHaveBeenCalled();
    const input = screen.getByRole('combobox');
    fireEvent.mouseDown(
      input.closest('.ant-select')!.querySelector('.ant-select-content') ?? input,
    );
    fireEvent.change(input, { target: { value: 'Taipei' } });
    const option = await screen.findByTitle('Taipei (xui-pool-1)');
    fireEvent.click(option);
    await waitFor(() => expect(onChange).toHaveBeenCalledWith('out:xui-pool-1', expect.anything()));
    expect(all).toHaveBeenCalled();
    all.mockRestore();
  });

  it('pins direct and automatic pools, then orders matching nodes by measured delay', () => {
    const options = upstreamChoices(
      ['HK offline', 'HK slow', 'HK direct', 'HK pool', 'HK fast', 'unrelated', 'child'],
      { 'HK fast': 'sub:2:fast' },
      [{ name: 'HK', tag: 'HK pool', region: 'HK' }],
      new Map([
        ['HK slow', { delay: 243 }],
        ['HK fast', { delay: 0 }],
        ['unrelated', { delay: 1 }],
        ['HK direct', { direct: true }],
      ]),
      'en-US',
    );
    render(<OutboundUpstreamSelect tag="child" choices={options} onChange={vi.fn()} />);
    const input = screen.getByRole('combobox');
    fireEvent.mouseDown(input.closest('.ant-select')!);
    const labels = () =>
      Array.from(document.querySelectorAll('.ant-select-dropdown .ant-select-item-option')).map(
        (el) => el.getAttribute('title'),
      );
    expect(labels()[0]).toBe('Direct connection');
    expect(labels()).not.toContain('child');
    fireEvent.change(input, { target: { value: 'hK' } });
    expect(labels()).toEqual([
      'HK direct',
      options.get('out:HK pool')!.label,
      'HK fast',
      'HK slow',
      'HK offline',
    ]);
    expect(screen.getByText('0 ms')).toBeTruthy();
  });
});
