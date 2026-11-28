import { useMemo, useState } from 'react';
import { Select } from 'antd';
import { useTranslation } from 'react-i18next';

import { formatOutboundTag } from '@/lib/xray/outbound-tag-label';
import { outboundRef } from './outbound-chains';

export function upstreamChoices(
  tags: string[],
  refs: Record<string, string> | undefined,
  pools: { name: string; tag: string }[] | undefined,
) {
  const poolNames = new Map(pools?.map(({ name, tag }) => [tag, name]));
  return new Map(
    tags.map((tag) => {
      const value = outboundRef(tag, refs);
      return [value, { value, tag, label: formatOutboundTag(tag, poolNames.get(tag)) }];
    }),
  );
}

export default function OutboundUpstreamSelect({
  tag,
  current,
  choices,
  onChange,
}: {
  tag: string;
  current?: string;
  choices: ReturnType<typeof upstreamChoices>;
  onChange: (parent?: string) => void;
}) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const options = useMemo(() => {
    // Closed selects need only their displayed value. Materialize the full searchable menu on demand.
    const list = open ? [...choices.values()].filter((option) => option.tag !== tag) : [];
    const selected = current ? choices.get(current) : undefined;
    if (current && !selected) {
      const label = current.startsWith('out:') ? current.slice(4) : current;
      list.push({
        value: current,
        tag: label,
        label: `${label} · ${t('pages.xray.outboundForm.dialerProxyMissing')}`,
      });
    } else if (selected && !open) {
      list.push(selected);
    }
    return list;
  }, [choices, tag, current, open, t]);

  return (
    <Select
      aria-label={`${t('pages.inbounds.form.dialerProxy')} · ${tag}`}
      allowClear
      showSearch={{ optionFilterProp: 'label' }}
      style={{ minWidth: 160, maxWidth: '100%' }}
      value={current}
      placeholder={t('pages.xray.outboundForm.dialerProxyPlaceholder')}
      options={options}
      onOpenChange={setOpen}
      onChange={onChange}
    />
  );
}
