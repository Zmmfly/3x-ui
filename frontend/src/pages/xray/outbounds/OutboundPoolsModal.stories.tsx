import { useState, type ComponentProps } from 'react';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { expect, fn, waitFor, within } from 'storybook/test';

import { keys } from '@/api/queryKeys';
import type { PoolState } from '@/schemas/outboundPool';
import OutboundPoolsModal from './OutboundPoolsModal';
import './OutboundsTab.css';

const first = 'SubscriptionWithAnUnbrokenNodeNameThatNeedsToWrapOnMobile-01';
const ipv6 = '2001:0db8:1234:5678:9abc:def0:1234:5678';

function PoolFixture(props: ComponentProps<typeof OutboundPoolsModal>) {
  const [client] = useState(() => {
    const query = new QueryClient({ defaultOptions: { queries: { enabled: false } } });
    const members = Array.from({ length: 16 }, (_, i) =>
      i === 0 ? first : `long-subscription-member-${i + 1}`,
    );
    query.setQueryData<PoolState>(keys.xray.outboundPools(), {
      pools: [
        {
          id: 1,
          tag: 'xui-pool-1',
          name: 'TeamWithAnUnbrokenNameThatNeedsToWrapOnMobile',
          members,
          weights: { [first]: 3 },
        },
      ],
      nodes: members.map((tag) => ({ tag, protocol: 'socks', subscriptionId: 3 })),
      health: {
        [first]: {
          tag: first,
          checkedAt: 1725000000000,
          healthy: true,
          delayMs: 0,
          jitterMs: 8,
          stability: 0.91,
          loadBps: 5120,
          ipv4: '192.0.2.7',
          ipv6,
          country: 'JP',
          geoUpdatedAt: 1725000000000,
          sampleCount: 5,
        },
      },
      policy: { autoRegion: false, probeInterval: 300, subscriptionIds: [] },
      subscriptions: [],
    });
    return query;
  });
  return (
    <QueryClientProvider client={client}>
      <OutboundPoolsModal {...props} />
    </QueryClientProvider>
  );
}

const meta = {
  title: 'Xray/Outbound pools',
  component: OutboundPoolsModal,
  args: { onClose: fn() },
  render: PoolFixture,
} satisfies Meta<typeof OutboundPoolsModal>;
export default meta;

export const ExpandedGroup: StoryObj<typeof meta> = {
  play: async ({ canvasElement, userEvent }) => {
    const dialog = await within(canvasElement.ownerDocument.body).findByRole('dialog', {
      name: 'Outbound pools',
    });
    const controls = within(dialog);
    const group = controls.getByRole('button', { name: /TeamWithAnUnbrokenName/ });
    await userEvent.click(group);
    const list = controls.getByRole('list', { name: 'Node health' });
    const card = within(list).getByText(first).closest('li')!;
    const exit = within(card).getByText('Egress').parentElement!;
    const lastProbe = within(card).getByText('Last probe').parentElement!;
    await waitFor(() => expect(within(exit).getByText(ipv6)).toBeVisible());
    await expect(within(card).getByText('0 ms')).toBeVisible();
    await expect(within(list).getAllByRole('listitem')).toHaveLength(10);
    await expect(controls.queryByRole('table')).toBeNull();
    const body = dialog.querySelector<HTMLElement>('.ant-modal-body')!;
    const originalWidth = dialog.style.width;
    try {
      for (const width of [304, 374, 788, 1000]) {
        dialog.style.width = width + 'px';
        await expect(body.scrollWidth).toBeLessThanOrEqual(body.clientWidth + 1);
        await expect(list.scrollWidth).toBeLessThanOrEqual(list.clientWidth + 1);
        await expect(card.scrollWidth).toBeLessThanOrEqual(card.clientWidth + 1);
        await expect(exit.getBoundingClientRect().bottom).toBeLessThanOrEqual(
          lastProbe.getBoundingClientRect().top,
        );
        const address = within(exit).getByText(ipv6).getBoundingClientRect();
        const timestamp = lastProbe.querySelector('dd')!.getBoundingClientRect();
        await expect(address.bottom).toBeLessThanOrEqual(timestamp.top);
        await expect(address.right).toBeLessThanOrEqual(card.getBoundingClientRect().right);
        await expect(timestamp.right).toBeLessThanOrEqual(card.getBoundingClientRect().right);
        const columns = getComputedStyle(list).gridTemplateColumns.split(' ').length;
        if (width <= 374) await expect(columns).toBe(1);
        if (width >= 788) await expect(columns).toBeGreaterThan(1);
      }
    } finally {
      dialog.style.width = originalWidth;
    }
    const panel = dialog.ownerDocument.getElementById(group.getAttribute('aria-controls')!)!;
    await userEvent.click(within(panel).getByRole('button', { name: /2$/ }));
    await expect(await within(panel).findByText('long-subscription-member-16')).toBeVisible();
    const search = within(panel).getByRole('searchbox', { name: 'Search' });
    await userEvent.type(search, 'MOBILE-01');
    await waitFor(() => expect(within(list).getAllByRole('listitem')).toHaveLength(1));
    await expect(within(list).getByText(ipv6)).toBeVisible();
    await userEvent.clear(search);
    await expect(within(list).getByText(first)).toBeVisible();
  },
};
