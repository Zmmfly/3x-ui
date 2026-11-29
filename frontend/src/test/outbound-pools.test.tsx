import '@testing-library/jest-dom/vitest';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';

import OutboundPoolsModal from '@/pages/xray/outbounds/OutboundPoolsModal';
import { HttpUtil, IntlUtil, Msg } from '@/utils';
import { chooseSelectOption, renderWithProviders } from '@/test/test-utils';

const path = '/panel/api/xray/outbound-pools';
const initial = {
  pools: [
    {
      id: 1,
      tag: 'xui-pool-1',
      name: 'Team A',
      region: '',
      members: ['relay-a', 'withdrawn'],
      weights: { 'relay-a': 3 },
    },
    {
      id: 2,
      tag: 'xui-pool-2',
      name: 'JP',
      region: 'JP',
      members: ['relay-a'],
      weights: { 'relay-a': 3 },
    },
  ],
  policy: { probeInterval: 300, autoRegion: true, subscriptionIds: [4] },
  health: {
    'relay-a': {
      tag: 'relay-a',
      checkedAt: 1725000000000,
      healthy: true,
      delayMs: 31,
      jitterMs: 8,
      stability: 0.91,
      loadBps: 5120,
      ipv4: '192.0.2.7',
      ipv6: '2001:0db8:1234:5678:9abc:def0:1234:5678',
      country: 'JP',
      geoUpdatedAt: 1725000000000,
      sampleCount: 5,
    },
  },
  nodes: ['relay-a', 'relay-b'].map((tag) => ({ tag, protocol: 'socks', subscriptionId: 4 })),
  subscriptions: [
    { id: 4, remark: 'Provider A' },
    { id: 6, remark: 'Provider B' },
  ],
};

afterEach(() => vi.restoreAllMocks());

function open() {
  const get = vi.spyOn(HttpUtil, 'get').mockResolvedValue(new Msg(true, '', initial));
  const post = vi.spyOn(HttpUtil, 'post').mockResolvedValue(new Msg(true, ''));
  renderWithProviders(<OutboundPoolsModal onClose={vi.fn()} />);
  return { get, post };
}

describe('outbound pool management', () => {
  it('edits persisted membership and keeps region pools managed by the probe', async () => {
    const { post } = open();
    const manual = (await screen.findByText('Team A')).closest('li')!;
    const regional = screen.getByText('xui-pool-2').closest('li')!;
    expect(within(regional).queryByRole('button', { name: 'Edit' })).toBeNull();
    fireEvent.click(within(manual).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit pool' });
    const name = within(dialog).getByLabelText('Name');
    fireEvent.change(name, { target: { value: 'Team B' } });
    const members = within(dialog).getByRole('combobox');
    chooseSelectOption(members.id, 'relay-b');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith(
        path + '/1',
        { name: 'Team B', members: ['relay-a', 'withdrawn', 'relay-b'] },
        { headers: { 'Content-Type': 'application/json' } },
      ),
    );
  });

  it('shows a first probe as pending alongside actual exit, latency and stability observations', async () => {
    open();
    fireEvent.click(await screen.findByRole('tab', { name: 'Node health' }));
    const observed = (await screen.findByText('relay-a')).closest('li')!;
    const pending = screen.getByText('relay-b').closest('li')!;
    expect(within(observed).getByText('192.0.2.7')).toBeInTheDocument();
    expect(within(observed).getByText('31 ms')).toBeInTheDocument();
    expect(within(observed).getByText('91%')).toBeInTheDocument();
    expect(within(observed).queryByText('Selection weight')).toBeNull();
    expect(within(pending).getByText('Awaiting first probe')).toBeInTheDocument();
    expect(within(pending).queryByText('Offline')).toBeNull();
  });

  it('keeps addresses and the last probe in distinct fields and exposes group-only weights and observation details', async () => {
    open();
    const toggle = await screen.findByRole('button', { name: /Team A.*xui-pool-1/ });
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    const group = within(document.getElementById(toggle.getAttribute('aria-controls')!)!);
    const node = within(group.getByText('relay-a').closest('li')!);
    const exit = node.getByText('Egress').nextElementSibling as HTMLElement;
    expect(within(exit).getByText('Japan')).toBeInTheDocument();
    expect(within(exit).getByText(initial.health['relay-a'].ipv6)).toBeInTheDocument();
    expect(node.getByText('Last probe').nextElementSibling).toHaveTextContent(
      IntlUtil.formatDate(initial.health['relay-a'].checkedAt),
    );
    expect(node.getByText('Selection weight').nextElementSibling).toHaveTextContent('3');
    fireEvent.click(node.getByText('More Information'));
    expect(node.getByText('Latency variation').nextElementSibling).toHaveTextContent('8 ms');
    expect(node.getByText('Exit IP observed').nextElementSibling).toHaveTextContent(
      IntlUtil.formatDate(initial.health['relay-a'].geoUpdatedAt),
    );
    const absent = within(group.getByText('withdrawn').closest('li')!);
    expect(absent.getByText('Disabled')).toBeInTheDocument();
    expect(absent.getByText('Selection weight').nextElementSibling).toHaveTextContent('0');
    expect(group.queryByRole('table')).toBeNull();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByText('relay-a')).toBeNull();
  });

  it('retains a changed probe cadence and scope over background health refetches', async () => {
    const { get, post } = open();
    fireEvent.click(await screen.findByRole('tab', { name: 'Probe settings' }));
    const interval = screen.getByRole('spinbutton');
    fireEvent.change(interval, { target: { value: '90' } });
    fireEvent.blur(interval);
    const sources = screen.getByRole('combobox');
    chooseSelectOption(sources.id, 'Provider B');
    get.mockResolvedValue(new Msg(true, '', { ...initial, health: {} }));
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    await waitFor(() => expect(get).toHaveBeenCalledTimes(2));
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith(
        path + '/policy',
        { probeInterval: 90, autoRegion: true, subscriptionIds: [4, 6] },
        { headers: { 'Content-Type': 'application/json' } },
      ),
    );
  });
});
