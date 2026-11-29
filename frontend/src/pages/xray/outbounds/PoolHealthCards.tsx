import { useMemo, useState } from 'react';
import { Empty, Input, Pagination } from 'antd';
import { useTranslation } from 'react-i18next';

import type { OutboundPool, PoolState } from '@/schemas/outboundPool';
import { IntlUtil, SizeFormatter } from '@/utils';
import { countryName } from './outbounds-tab-helpers';

const pageSize = 10;

interface CardProps {
  tag: string;
  health?: PoolState['health'][string];
  available: boolean;
  weight?: number;
}

function PoolHealthCard({ tag, health, available, weight }: CardProps) {
  const { t, i18n } = useTranslation();
  const probe = health?.checkedAt ? health : undefined;
  const region = countryName(health?.country, i18n.language);
  const status = !available
    ? 'disabled'
    : !probe
      ? 'pages.xray.outboundPools.pending'
      : probe.healthy
        ? 'online'
        : 'offline';
  return (
    <li className="pool-health-card">
      <div className="pool-health-head">
        <strong dir="auto">{tag}</strong>
        <span className="pool-health-status" data-status={status}>
          {t(status)}
        </span>
      </div>
      {(probe || weight !== undefined) && (
        <dl className="pool-health-metrics">
          {probe?.healthy && (
            <div>
              <dt>{t('pages.inbounds.form.scanLatency')}</dt>
              <dd>{Math.round(probe.delayMs)} ms</dd>
            </div>
          )}
          {probe && (
            <>
              <div>
                <dt>{t('pages.xray.outboundPools.stability')}</dt>
                <dd>{Math.round(probe.stability * 100)}%</dd>
              </div>
              <div>
                <dt>{t('pages.xray.outboundPools.trafficRate')}</dt>
                <dd>{SizeFormatter.speedFormat(probe.loadBps)}</dd>
              </div>
            </>
          )}
          {weight !== undefined && (
            <div>
              <dt>{t('pages.xray.outboundPools.weight')}</dt>
              <dd>{weight}</dd>
            </div>
          )}
        </dl>
      )}
      <dl className="pool-health-observations">
        <div className="pool-health-egress">
          <dt>{t('pages.xray.outbound.egress')}</dt>
          <dd>
            {region && <span>{region}</span>}
            {health?.ipv4 && <code dir="ltr">{health.ipv4}</code>}
            {health?.ipv6 && <code dir="ltr">{health.ipv6}</code>}
            {!region && !health?.ipv4 && !health?.ipv6 && '—'}
          </dd>
        </div>
        <div className="pool-health-last-probe">
          <dt>{t('pages.xray.outboundPools.lastProbe')}</dt>
          <dd>{probe ? IntlUtil.formatDate(probe.checkedAt) : '—'}</dd>
        </div>
      </dl>
      {(probe || !!health?.geoUpdatedAt) && (
        <details className="pool-health-details">
          <summary>{t('info')}</summary>
          <dl className="pool-health-observations">
            {probe && (
              <div>
                <dt>{t('pages.xray.outboundPools.jitter')}</dt>
                <dd>{Math.round(probe.jitterMs)} ms</dd>
              </div>
            )}
            {!!health?.geoUpdatedAt && (
              <div>
                <dt>{t('pages.xray.outboundPools.geoTime')}</dt>
                <dd>{IntlUtil.formatDate(health.geoUpdatedAt)}</dd>
              </div>
            )}
          </dl>
        </details>
      )}
    </li>
  );
}

interface Props {
  tags: string[];
  state: PoolState;
  weights?: OutboundPool['weights'];
}

export default function PoolHealthCards({ tags, state, weights }: Props) {
  const { t } = useTranslation();
  const [search, setSearch] = useState('');
  const [page, setPage] = useState(1);
  const available = useMemo(() => new Set(state.nodes.map((node) => node.tag)), [state.nodes]);
  const needle = search.trim().toLowerCase();
  const filtered = needle ? tags.filter((tag) => tag.toLowerCase().includes(needle)) : tags;
  const current = Math.min(page, Math.max(1, Math.ceil(filtered.length / pageSize)));
  const start = (current - 1) * pageSize;
  return (
    <div className="outbound-pool-health">
      {(tags.length > pageSize || !!search) && (
        <Input.Search
          aria-label={t('search')}
          placeholder={t('search')}
          allowClear
          value={search}
          onChange={(event) => {
            setSearch(event.target.value);
            setPage(1);
          }}
        />
      )}
      {filtered.length ? (
        <ul className="pool-health-grid" aria-label={t('pages.xray.outboundPools.health')}>
          {filtered.slice(start, start + pageSize).map((tag) => (
            <PoolHealthCard
              key={tag}
              tag={tag}
              health={state.health[tag]}
              available={available.has(tag)}
              weight={weights ? (weights[tag] ?? 0) : undefined}
            />
          ))}
        </ul>
      ) : (
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={t(needle ? 'pages.xray.outboundSub.noMatchingNodes' : 'noData')}
        />
      )}
      <Pagination
        current={current}
        pageSize={pageSize}
        total={filtered.length}
        onChange={setPage}
        hideOnSinglePage
        showSizeChanger={false}
        showLessItems
        size="small"
        align="end"
      />
    </div>
  );
}
