import { useMemo, useState } from 'react';
import { Select } from 'antd';
import { useTranslation } from 'react-i18next';

import { formatOutboundTag } from '@/lib/xray/outbound-tag-label';
import { outboundRef } from './outbound-chains';
import { countryName } from './outbounds-tab-helpers';

export interface CandidateInfo {
  name?: string;
  direct?: boolean;
  automatic?: boolean;
  delay?: number;
}

interface UpstreamOption {
  value: string;
  tag: string;
  label: string;
  priority: number;
  delay?: number;
}

export function upstreamChoices(
  tags: string[],
  refs: Record<string, string> | undefined,
  pools?: { name: string; tag: string; region?: string | null }[],
  info?: Map<string, CandidateInfo>,
  locale?: string,
) {
  const poolByTag = new Map(pools?.map((pool) => [pool.tag, pool]));
  return new Map<string, UpstreamOption>(
    tags.map((tag) => {
      const value = outboundRef(tag, refs);
      const node = info?.get(tag);
      const pool = poolByTag.get(tag);
      const region = countryName(pool?.region ?? undefined, locale);
      const name =
        region && pool && !pool.name.includes(region)
          ? `${pool.name} · ${region}`
          : pool?.name || node?.name;
      const priority = node?.direct ? 1 : pool?.region || node?.automatic ? 2 : 3;
      return [
        value,
        {
          value,
          tag,
          label: formatOutboundTag(tag, name === tag ? undefined : name),
          priority,
          delay: node?.delay,
        },
      ];
    }),
  );
}

export default function OutboundUpstreamSelect({
  tag,
  label = tag,
  current,
  choices,
  onChange,
  id,
  previousTag,
}: {
  tag: string;
  label?: string;
  id?: string;
  previousTag?: string;
  current?: string;
  choices: ReturnType<typeof upstreamChoices>;
  onChange: (parent?: string) => void;
}) {
  const { t, i18n } = useTranslation();
  const collator = useMemo(
    () => new Intl.Collator(i18n.language, { numeric: true, sensitivity: 'base' }),
    [i18n.language],
  );
  const [open, setOpen] = useState(false);
  const options = useMemo(() => {
    // Closed selects need only their displayed value. Materialize the full searchable menu on demand.
    const direct = { value: '', tag: '', label: t('pages.settings.panelOutboundPh'), priority: 0 };
    const list = open
      ? [
          direct,
          ...Array.from(choices.values()).filter(
            (option) => option.tag !== tag && option.tag !== previousTag,
          ),
        ]
      : [];
    if (!open && !current) list.push(direct);
    const selected = current ? choices.get(current) : undefined;
    if (current && !selected) {
      const label = current.startsWith('out:') ? current.slice(4) : current;
      list.push({
        value: current,
        tag: label,
        label: `${label} · ${t('pages.xray.outboundForm.dialerProxyMissing')}`,
        priority: 4,
      });
    } else if (selected && !open) {
      list.push(selected);
    }
    return list;
  }, [choices, tag, previousTag, current, open, t]);

  return (
    <Select<string, UpstreamOption>
      id={id}
      aria-label={`${t('pages.inbounds.form.dialerProxy')} · ${label}`}
      allowClear={!!current}
      showSearch={{
        optionFilterProp: 'label',
        filterSort: (a, b) =>
          a.priority - b.priority ||
          (a.delay ?? Infinity) - (b.delay ?? Infinity) ||
          collator.compare(a.label, b.label),
      }}
      className="outbound-upstream-select"
      value={current || ''}
      placeholder={t('pages.xray.outboundForm.dialerProxyPlaceholder')}
      options={options}
      optionRender={({ data }) => (
        <span className="outbound-upstream-option">
          <span>{data.label}</span>
          {data.delay != null && <small>{data.delay} ms</small>}
        </span>
      )}
      onOpenChange={setOpen}
      onChange={onChange}
    />
  );
}
