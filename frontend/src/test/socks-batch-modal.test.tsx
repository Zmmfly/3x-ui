import '@testing-library/jest-dom/vitest';
import { fireEvent, screen, within } from '@testing-library/react';
import { expect, it, vi } from 'vitest';

import type { SetTemplate, XraySettingsValue } from '@/hooks/useXraySetting';
import OutboundsTab from '@/pages/xray/outbounds/OutboundsTab';
import { chooseSelectOption, renderWithProviders } from './test-utils';

it('adds a validated batch with one subscription upstream in one template update', async () => {
  const initial: XraySettingsValue = { outbounds: [{ tag: 'blocked', protocol: 'blackhole' }] };
  const setTemplate = vi.fn<SetTemplate>();
  renderWithProviders(
    <OutboundsTab
      templateSettings={initial}
      setTemplateSettings={setTemplate}
      outboundsTraffic={[]}
      outboundTestStates={{}}
      subscriptionTestStates={{}}
      testingAll={false}
      inboundTags={[]}
      subscriptionOutboundTags={['relay']}
      subscriptionOutboundRefs={{ relay: 'sub:7:relay-id' }}
      outboundPools={[{ name: 'Team', tag: 'xui-pool-3' }]}
      isMobile={false}
      onResetTraffic={vi.fn()}
      onTest={vi.fn()}
      onTestSubscription={vi.fn()}
      onTestAll={vi.fn()}
      onShowWarp={vi.fn()}
      onShowNord={vi.fn()}
      onShowPia={vi.fn()}
    />,
  );
  fireEvent.click(screen.getByRole('button', { name: 'Batch add SOCKS' }));
  const dialog = within(await screen.findByRole('dialog', { name: 'Batch add SOCKS' }));
  const add = dialog.getByRole('button', { name: 'Add' });
  const links = dialog.getByRole('textbox', { name: 'SOCKS links (one per line)' });
  const format = dialog.getByRole('textbox', { name: 'Tag template' });
  expect(format).toHaveValue('{date}-{time}-{seq}');
  expect(add).toBeDisabled();
  const urls = 'socks5://alice:first@a.example:1080\nsocks5h://bob:second@b.example:1081';
  fireEvent.change(links, { target: { value: urls + '\ninvalid' } });
  expect(await dialog.findByText(/Line 3.*valid SOCKS5/)).toBeInTheDocument();
  expect(add).toBeDisabled();
  fireEvent.change(links, { target: { value: urls } });
  for (const tag of ['blocked', 'xui-pool-3', 'relay']) {
    fireEvent.change(format, { target: { value: tag } });
    expect(await dialog.findByText(/Line 1.*already used/)).toBeInTheDocument();
    expect(add).toBeDisabled();
  }
  fireEvent.change(format, { target: { value: '{host}-{seq:2}' } });
  expect(dialog.getByText('b.example-02')).toBeInTheDocument();
  expect(dialog.getByText('b.example-02').closest('ul')).not.toHaveTextContent(/first|second/);
  chooseSelectOption(dialog.getByRole('combobox').id, 'relay');
  expect(setTemplate).not.toHaveBeenCalled();
  fireEvent.click(add);
  expect(setTemplate).toHaveBeenCalledTimes(1);
  const change = setTemplate.mock.calls[0][0];
  if (typeof change !== 'function') throw new Error('Expected a template updater');
  const saved = change(initial)!;
  expect(saved.outbounds?.map((node) => node.tag)).toEqual([
    'blocked',
    'a.example-01',
    'b.example-02',
  ]);
  expect(saved.xuiOutboundChains).toEqual({
    'out:a.example-01': 'sub:7:relay-id',
    'out:b.example-02': 'sub:7:relay-id',
  });
  for (const node of saved.outbounds!.slice(1)) {
    expect(node.streamSettings).toEqual({ sockopt: { dialerProxy: 'relay' } });
  }
  expect(saved.outbounds![2].targetStrategy).toBe('AsIs');
  expect(initial.outbounds).toHaveLength(1);
});
