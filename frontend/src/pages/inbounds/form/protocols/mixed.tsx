import { NativeSelect } from '@/components/form/NativeSelect';
import { useTranslation } from 'react-i18next';
import { Input, Switch } from 'antd';

import { FormField } from '@/components/form/rhf';
import AccountsList from './accounts-list';

export function SocksUdpFields({ enabled }: { enabled: boolean }) {
  return (
    <>
      <FormField name={['settings', 'udp']} label="UDP" valueProp="checked">
        <Switch />
      </FormField>
      {enabled && (
        <FormField name={['settings', 'ip']} label="UDP IP">
          <Input />
        </FormField>
      )}
    </>
  );
}

export default function MixedFields({ mixedUdpOn }: { mixedUdpOn: boolean }) {
  const { t } = useTranslation();
  return (
    <>
      <AccountsList />
      <FormField name={['settings', 'auth']} label={t('pages.inbounds.info.auth')}>
        <NativeSelect
          options={[
            { value: 'noauth', label: 'noauth' },
            { value: 'password', label: 'password' },
          ]}
        />
      </FormField>
      <SocksUdpFields enabled={mixedUdpOn} />
    </>
  );
}
