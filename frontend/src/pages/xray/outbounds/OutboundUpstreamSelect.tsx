import { Select } from 'antd';
import { useTranslation } from 'react-i18next';

import { displayOutboundRef, outboundRef } from './outbound-chains';

export default function OutboundUpstreamSelect({
  tag,
  current,
  refs,
  options,
  onChange,
}: {
  tag: string;
  current?: string;
  refs?: Record<string, string>;
  options: string[];
  onChange: (parent?: string) => void;
}) {
  const { t } = useTranslation();
  const choices = options
    .filter((item) => item !== tag)
    .map((item) => ({ value: outboundRef(item, refs), label: item }));
  if (current && !choices.some((option) => option.value === current)) {
    choices.push({
      value: current,
      label: `${displayOutboundRef(current, refs)} · ${t('pages.xray.outboundForm.dialerProxyMissing')}`,
    });
  }
  return (
    <Select
      aria-label={`${t('pages.inbounds.form.dialerProxy')} · ${tag}`}
      allowClear
      showSearch={{ optionFilterProp: 'label' }}
      style={{ minWidth: 160, maxWidth: '100%' }}
      value={current}
      placeholder={t('pages.xray.outboundForm.dialerProxyPlaceholder')}
      options={choices}
      onChange={onChange}
    />
  );
}
