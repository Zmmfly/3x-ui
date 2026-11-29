import { useId, useMemo, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Checkbox, Empty, Pagination, Select, Tag, Tooltip } from 'antd';
import { LoadingOutlined, SwapOutlined, ThunderboltOutlined } from '@ant-design/icons';

import { IntlUtil, SizeFormatter } from '@/utils';
import type { PoolState } from '@/schemas/outboundPool';
import type {
  OutboundTestMode,
  OutboundTestState,
  OutboundTrafficRow,
} from '@/hooks/useXraySetting';

import type { OutboundRow } from './outbounds-tab-types';
import TestResultPopover from './TestResultPopover';
import {
  effectiveTestMode,
  hasStreamTags,
  isTesting,
  isUntestable,
  latestOutboundCheck,
  measuredDelay,
  nativeProxy,
  outboundAddresses,
  showSecurity,
  testModeLabel,
} from './outbounds-tab-helpers';

const pageSize = 20;
const allSources = 0;
const orders = ['original', 'trafficDesc', 'trafficAsc', 'latencyAsc', 'latencyDesc'] as const;
type CardOrder = (typeof orders)[number];

interface SubscriptionOutboundsProps {
  subscriptionOutbounds: unknown[];
  poolState?: Pick<PoolState, 'subscriptions' | 'nodes' | 'health'>;
  upstreamSelect?: (tag: string) => ReactNode;
  outboundsTraffic: OutboundTrafficRow[];
  subscriptionTestStates: Record<string, OutboundTestState>;
  testMode: OutboundTestMode;
  modeForRow?: (row: OutboundRow) => OutboundTestMode;
  onTestSubscription: (outbound: Record<string, unknown>, mode: string) => void;
}

// Refresh owns the protocol settings. Local upstream choices and traffic are shown alongside them.
export default function SubscriptionOutbounds({
  subscriptionOutbounds,
  poolState,
  upstreamSelect,
  outboundsTraffic,
  subscriptionTestStates,
  testMode,
  modeForRow = (row) => effectiveTestMode(row, testMode),
  onTestSubscription,
}: SubscriptionOutboundsProps) {
  const { t } = useTranslation();
  const sourceInputId = useId();
  const [sourceId, setSourceId] = useState(allSources);
  const [hideFailed, setHideFailed] = useState(false);
  const [sortOrder, setSortOrder] = useState<CardOrder>('original');
  const [page, setPage] = useState(1);
  const health = poolState?.health;
  const sourceByTag = useMemo(
    () => new Map(poolState?.nodes.map(({ tag, subscriptionId }) => [tag, subscriptionId])),
    [poolState?.nodes],
  );
  const sourceNames = useMemo(
    () =>
      new Map(
        poolState?.subscriptions.map(({ id, remark }) => [
          id,
          remark.trim() ? `${remark.trim()} (#${id})` : `#${id}`,
        ]),
      ),
    [poolState?.subscriptions],
  );
  if (poolState && sourceId !== allSources && !sourceNames.has(sourceId)) {
    setSourceId(allSources);
    setPage(1);
  }
  const sourceRows = useMemo(() => {
    const items = (subscriptionOutbounds as Omit<OutboundRow, 'key'>[]).map((item, key) => ({
      ...item,
      key,
    }));
    return sourceId === allSources
      ? items
      : items.filter((item) => sourceByTag.get(item?.tag ?? '') === sourceId);
  }, [subscriptionOutbounds, sourceId, sourceByTag]);
  const trafficByTag = useMemo(
    () => new Map(outboundsTraffic.map((traffic) => [traffic.tag, traffic])),
    [outboundsTraffic],
  );
  const cards = useMemo(() => {
    const filtered = [];
    for (const row of sourceRows) {
      const tag = row.tag ?? '';
      const test = subscriptionTestStates[tag];
      const probe = health?.[tag];
      const check = latestOutboundCheck(test, probe);
      if (hideFailed && check && !('success' in check ? check.success : check.healthy)) continue;
      const traffic = trafficByTag.get(tag);
      const up = traffic?.up ?? 0;
      const down = traffic?.down ?? 0;
      filtered.push({
        row,
        check,
        up,
        down,
        totalTraffic: up + down,
        delay: measuredDelay(test, probe),
      });
    }
    if (sortOrder === 'original') return filtered;
    if (sortOrder === 'trafficDesc' || sortOrder === 'trafficAsc') {
      return filtered.sort((a, b) =>
        sortOrder === 'trafficDesc'
          ? b.totalTraffic - a.totalTraffic
          : a.totalTraffic - b.totalTraffic,
      );
    }
    return filtered.sort((a, b) => {
      if (a.delay === b.delay) return 0;
      if (a.delay == null) return 1;
      if (b.delay == null) return -1;
      return sortOrder === 'latencyAsc' ? a.delay - b.delay : b.delay - a.delay;
    });
  }, [sourceRows, hideFailed, subscriptionTestStates, health, trafficByTag, sortOrder]);
  const total = cards.length;
  const current = Math.min(page, Math.max(1, Math.ceil(total / pageSize)));
  const start = (current - 1) * pageSize;
  const hasSources = subscriptionOutbounds.length > 0 || sourceNames.size > 0;
  const pagination = (
    <Pagination
      current={current}
      pageSize={pageSize}
      total={total}
      onChange={setPage}
      hideOnSinglePage
      showSizeChanger={false}
      size="small"
      align="end"
    />
  );

  const identityCell = (record: OutboundRow, position: number) => {
    const source = sourceNames.get(sourceByTag.get(record.tag ?? '') ?? allSources);
    const proxy = nativeProxy(record);
    const name = proxy && record.settings?.displayName;
    const displayName = typeof name === 'string' && name ? name : record.tag;
    const provider = proxy && record.settings?.provider;
    return (
      <div className="identity-cell">
        <div className="subscription-outbound-name">
          <span className="card-num">{position}</span>
          <span className="subscription-outbound-label" title={displayName}>
            {displayName || '—'}
          </span>
        </div>
        {record.tag && displayName !== record.tag && (
          <span className="subscription-outbound-tag" title={record.tag}>
            {record.tag}
          </span>
        )}
        <div className="protocol-line">
          <Tag color="green">{typeof proxy?.type === 'string' ? proxy.type : record.protocol}</Tag>
          {sourceId === allSources && source && sourceNames.size > 1 && (
            <Tag title={source}>{source}</Tag>
          )}
          {typeof provider === 'string' && provider && <Tag title={provider}>{provider}</Tag>}
          {hasStreamTags(record) && (
            <>
              <Tag>{record.streamSettings?.network}</Tag>
              {showSecurity(record.streamSettings?.security) && (
                <Tag color="purple">{record.streamSettings?.security}</Tag>
              )}
            </>
          )}
        </div>
      </div>
    );
  };

  const addressCell = (record: OutboundRow) => {
    const addrs = outboundAddresses(record);
    if (!addrs.length) return null;
    return (
      <div className="address-list">
        {addrs.map((addr) => (
          <Tooltip key={addr} title={addr}>
            <span className="address-pill">{addr}</span>
          </Tooltip>
        ))}
      </div>
    );
  };

  const trafficCell = (card: (typeof cards)[number]) => {
    const total = SizeFormatter.sizeFormat(card.totalTraffic);
    const label = `${t('pages.groups.totalTraffic')} ${total}`;
    return (
      <Tooltip
        trigger={['hover', 'focus', 'click']}
        title={
          <>
            <div>{label}</div>
            <div>
              {t('pages.groups.upload')} ↑ {SizeFormatter.sizeFormat(card.up)}
            </div>
            <div>
              {t('pages.groups.download')} ↓ {SizeFormatter.sizeFormat(card.down)}
            </div>
          </>
        }
      >
        <button type="button" className="subscription-outbound-traffic" aria-label={label}>
          <SwapOutlined rotate={90} aria-hidden /> {total}
        </button>
      </Tooltip>
    );
  };

  const latencyCell = (record: OutboundRow, check: ReturnType<typeof latestOutboundCheck>) => {
    const key = record.tag || '';
    if (isTesting(subscriptionTestStates, key))
      return <LoadingOutlined aria-label={t('loading')} />;
    if (!check) return <span className="empty">—</span>;
    if ('success' in check) return <TestResultPopover result={check} />;
    return (
      <Tooltip
        title={`${t('pages.xray.outboundPools.lastProbe')} ${IntlUtil.formatDate(check.checkedAt)}`}
      >
        <Tag color={check.healthy ? 'success' : 'error'}>
          {check.healthy ? `${Math.round(check.delayMs)} ms` : t('offline')}
        </Tag>
      </Tooltip>
    );
  };

  const testButton = (record: OutboundRow) => {
    const key = record.tag || '';
    return (
      <Tooltip title={`${t('check')} (${testModeLabel(modeForRow(record), t)})`}>
        <Button
          aria-label={t('check')}
          type="primary"
          shape="circle"
          size="small"
          loading={isTesting(subscriptionTestStates, key)}
          disabled={!record.tag || isUntestable(record) || isTesting(subscriptionTestStates, key)}
          icon={<ThunderboltOutlined aria-hidden />}
          onClick={() => onTestSubscription(record as unknown as Record<string, unknown>, testMode)}
        />
      </Tooltip>
    );
  };

  const header = (
    <div className="subscription-outbounds-head">
      <h3 className="subscription-outbounds-title" id={`${sourceInputId}-title`}>
        {t('pages.xray.outboundSub.fromSubsTitle')}
      </h3>
      <div className="subscription-outbounds-desc">{t('pages.xray.outboundSub.fromSubsDesc')}</div>
      {hasSources && (
        <div className="subscription-outbounds-filters">
          <div className="subscription-outbounds-source">
            <label htmlFor={sourceInputId}>{t('pages.xray.outboundSub.filterSource')}</label>
            <Select
              id={sourceInputId}
              value={sourceId}
              showSearch={{ optionFilterProp: 'label' }}
              options={[
                { value: allSources, label: t('pages.xray.outboundSub.allSources') },
                ...Array.from(sourceNames, ([value, label]) => ({ value, label })),
              ]}
              onChange={(id) => {
                setSourceId(id);
                setPage(1);
              }}
            />
          </div>
          <div className="outbound-card-sort">
            <label htmlFor={`${sourceInputId}-sort`}>{t('sort')}</label>
            <Select<CardOrder>
              id={`${sourceInputId}-sort`}
              value={sortOrder}
              options={orders.map((order) => ({
                value: order,
                label: t(`pages.xray.cardOrder.${order}`),
              }))}
              onChange={(order) => {
                setSortOrder(order);
                setPage(1);
              }}
            />
          </div>
          <Checkbox
            checked={hideFailed}
            onChange={(e) => {
              setHideFailed(e.target.checked);
              setPage(1);
            }}
          >
            {t('pages.xray.outboundSub.hideFailed')}
          </Checkbox>
          <span>
            {t('menu.nodes')} {total} / {sourceRows.length}
          </span>
        </div>
      )}
    </div>
  );
  const empty = (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={hasSources ? t('pages.xray.outboundSub.noMatchingNodes') : t('noData')}
    />
  );

  return (
    <section className="subscription-outbounds" aria-labelledby={`${sourceInputId}-title`}>
      {header}
      {total === 0 ? (
        empty
      ) : (
        <ul className="subscription-outbound-grid">
          {cards.slice(start, start + pageSize).map((card, i) => (
            <li key={card.row.tag || card.row.key} className="subscription-outbound-card">
              {identityCell(card.row, start + i + 1)}
              {addressCell(card.row)}
              <div className="subscription-outbound-controls">
                {card.row.tag && upstreamSelect?.(card.row.tag)}
                <div className="subscription-outbound-stats">
                  {trafficCell(card)}
                  <span className="subscription-outbound-probe">
                    {latencyCell(card.row, card.check)}
                    {testButton(card.row)}
                  </span>
                </div>
              </div>
            </li>
          ))}
        </ul>
      )}
      {pagination}
    </section>
  );
}
