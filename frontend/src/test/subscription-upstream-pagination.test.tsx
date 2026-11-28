import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';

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
});
