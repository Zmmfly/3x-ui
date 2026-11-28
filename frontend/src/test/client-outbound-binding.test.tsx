import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { describe, expect, it, vi } from 'vitest';

import { keys } from '@/api/queryKeys';
import { AllSetting } from '@/models/setting';
import ClientFormModal from '@/pages/clients/ClientFormModal';
import GeneralTab from '@/pages/settings/GeneralTab';
import { chooseSelectOption, makeTestQueryClient, renderWithProviders } from './test-utils';

function configCache() {
  const queryClient = makeTestQueryClient();
  queryClient.setQueryData(keys.xray.config(), {
    xraySetting: {
      outbounds: [{ tag: 'office-proxy', protocol: 'socks' }],
      routing: { balancers: [{ tag: 'round-robin' }] },
    },
    subscriptionOutboundTags: ['subscription-node'],
    outboundPools: [{ tag: 'xui-pool-7', name: 'Tokyo' }],
  });
  return queryClient;
}

describe('client outbound binding', () => {
  it('creates a client with an outbound obtained from a subscription', async () => {
    const save = vi.fn().mockResolvedValue({ success: true });
    renderWithProviders(
      <ClientFormModal
        open
        mode="add"
        client={null}
        inbounds={[{ id: 2, tag: 'proxy-in', protocol: 'vless', enable: true }]}
        onOpenChange={() => {}}
        save={save}
      />,
      { queryClient: configCache() },
    );

    const picker = await screen.findByRole('combobox', { name: 'Client outbound' });
    chooseSelectOption(picker.id, 'subscription-node');
    chooseSelectOption(screen.getByRole('combobox', { name: 'Attached inbounds' }).id, 'proxy-in');
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() =>
      expect(save).toHaveBeenCalledWith(
        expect.objectContaining({
          client: expect.objectContaining({ outboundTag: 'subscription-node' }),
          inboundIds: [2],
        }),
        expect.anything(),
      ),
    );
  });

  it('preserves an unavailable binding on edit until the operator clears it', async () => {
    const save = vi.fn().mockResolvedValue({ success: false });
    renderWithProviders(
      <ClientFormModal
        open
        mode="edit"
        client={{ email: 'test-user', enable: true, outboundTag: 'offline-node' }}
        inbounds={[]}
        onOpenChange={() => {}}
        save={save}
      />,
      { queryClient: configCache() },
    );

    await screen.findByText('offline-node');
    const submit = screen.getByRole('button', { name: 'Save' });
    fireEvent.click(submit);
    await waitFor(() => expect(save).toHaveBeenCalled());
    expect(save.mock.calls[0][0]).not.toHaveProperty('outboundTag');
    const picker = screen.getByRole('combobox', { name: 'Client outbound' });
    const clearButton = within(picker.closest('.ant-select') as HTMLElement).getByRole('button');
    fireEvent.click(clearButton);
    fireEvent.click(submit);
    await waitFor(() =>
      expect(save).toHaveBeenLastCalledWith(
        expect.objectContaining({ outboundTag: '' }),
        expect.anything(),
      ),
    );
  });

  it('omits an untouched binding when the editor only has a slim client record', async () => {
    const save = vi.fn().mockResolvedValue({ success: true });
    renderWithProviders(
      <ClientFormModal
        open
        mode="edit"
        client={{ email: 'unhydrated-user', enable: true }}
        inbounds={[]}
        onOpenChange={() => {}}
        save={save}
      />,
      { queryClient: configCache() },
    );

    fireEvent.change(await screen.findByLabelText('Comment'), { target: { value: 'note' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(save).toHaveBeenCalled());
    expect(save.mock.calls[0][0]).not.toHaveProperty('outboundTag');
  });

  it('updates the default for unbound clients without changing panel traffic', async () => {
    const updateSetting = vi.fn();
    renderWithProviders(
      <MemoryRouter>
        <GeneralTab
          allSetting={new AllSetting({ panelOutbound: 'office-proxy' })}
          updateSetting={updateSetting}
        />
      </MemoryRouter>,
      { queryClient: configCache() },
    );

    const picker = await screen.findByRole('combobox', { name: 'Outbound for unbound clients' });
    chooseSelectOption(picker.id, 'subscription-node');
    expect(updateSetting).toHaveBeenCalledWith({ defaultOutboundTag: 'subscription-node' });
    chooseSelectOption(picker.id, 'Tokyo (xui-pool-7)');
    expect(updateSetting).toHaveBeenLastCalledWith({ defaultOutboundTag: 'xui-pool-7' });
  });
});
