import { useId, useMemo, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Checkbox, Empty, Pagination, Select, Table, Tag, Tooltip } from 'antd';
import { ThunderboltOutlined, LoadingOutlined } from '@ant-design/icons';
import type { ColumnsType } from 'antd/es/table';

import { IntlUtil, SizeFormatter } from '@/utils';
import { OutboundProtocols as Protocols } from '@/schemas/primitives';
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
  isTesting,
  isUntestable,
  nativeProxy,
  outboundAddresses,
  showSecurity,
  testModeLabel,
  trafficFor,
} from './outbounds-tab-helpers';

const pageSize = 20;
const allSources = 0;

function latestCheck(
  test: OutboundTestState | undefined,
  probe: PoolState['health'][string] | undefined,
) {
  if (!probe?.checkedAt) return test?.result;
  if (test?.result && (test.checkedAt == null || test.checkedAt >= probe.checkedAt))
    return test.result;
  return probe;
}

interface SubscriptionOutboundsProps {
  subscriptionOutbounds: unknown[];
  poolState?: Pick<PoolState, 'subscriptions' | 'nodes' | 'health'>;
  upstreamSelect?: (tag: string) => ReactNode;
  outboundsTraffic: OutboundTrafficRow[];
  subscriptionTestStates: Record<string, OutboundTestState>;
  testMode: OutboundTestMode;
  isMobile: boolean;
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
  isMobile,
  onTestSubscription,
}: SubscriptionOutboundsProps) {
  const { t } = useTranslation();
  const sourceInputId = useId();
  const [sourceId, setSourceId] = useState(allSources);
  const [hideFailed, setHideFailed] = useState(false);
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
    const items = subscriptionOutbounds as Omit<OutboundRow, 'key'>[];
    return sourceId === allSources
      ? items
      : items.filter((item) => sourceByTag.get(item?.tag ?? '') === sourceId);
  }, [subscriptionOutbounds, sourceId, sourceByTag]);
  const filtered = useMemo(() => {
    if (!hideFailed) return sourceRows;
    return sourceRows.filter((item) => {
      const tag = item?.tag ?? '';
      const check = latestCheck(subscriptionTestStates[tag], health?.[tag]);
      return !check || ('success' in check ? check.success : check.healthy);
    });
  }, [sourceRows, hideFailed, subscriptionTestStates, health]);
  const total = filtered.length;
  const current = Math.min(page, Math.max(1, Math.ceil(total / pageSize)));
  const start = (current - 1) * pageSize;
  const rows = filtered
    .slice(start, start + pageSize)
    .map((item, i) => ({ ...item, key: start + i }));
  if (subscriptionOutbounds.length === 0 && sourceNames.size === 0) return null;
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

  const identityCell = (record: OutboundRow) => {
    const source = sourceNames.get(sourceByTag.get(record.tag ?? '') ?? allSources);
    const proxy = nativeProxy(record);
    const displayName = proxy && record.settings?.displayName;
    const provider = proxy && record.settings?.provider;
    return (
      <div className="identity-cell">
        <Tooltip title={record.tag}>
          <span className="tag-name">{record.tag || '—'}</span>
        </Tooltip>
        {typeof displayName === 'string' && displayName && displayName !== record.tag && (
          <span className="tag-name" title={displayName}>
            {displayName}
          </span>
        )}
        <div className="protocol-line">
          <Tag color="green">{typeof proxy?.type === 'string' ? proxy.type : record.protocol}</Tag>
          {sourceId === allSources && source && sourceNames.size > 1 && <Tag>{source}</Tag>}
          {typeof provider === 'string' && provider && <Tag>{provider}</Tag>}
          {[Protocols.VMess, Protocols.VLESS, Protocols.Trojan, Protocols.Shadowsocks].includes(
            record.protocol as never,
          ) && (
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
    return (
      <div className="address-list">
        {addrs.length === 0 ? (
          <span className="empty">—</span>
        ) : (
          addrs.map((addr) => (
            <Tooltip key={addr} title={addr}>
              <span className="address-pill">{addr}</span>
            </Tooltip>
          ))
        )}
      </div>
    );
  };

  const trafficCell = (record: OutboundRow) => {
    const tr = trafficFor(outboundsTraffic, record);
    return (
      <>
        <span className="traffic-up">↑ {SizeFormatter.sizeFormat(tr.up)}</span>
        <span className="traffic-sep" />
        <span className="traffic-down">↓ {SizeFormatter.sizeFormat(tr.down)}</span>
      </>
    );
  };

  const latencyCell = (record: OutboundRow) => {
    const key = record.tag || '';
    if (isTesting(subscriptionTestStates, key))
      return <LoadingOutlined aria-label={t('loading')} />;
    const check = latestCheck(subscriptionTestStates[key], health?.[key]);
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
      <Tooltip title={`${t('check')} (${testModeLabel(effectiveTestMode(record, testMode), t)})`}>
        <Button
          aria-label={t('check')}
          type="primary"
          shape="circle"
          size={isMobile ? 'small' : undefined}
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
      <div className="subscription-outbounds-title">
        {t('pages.xray.outboundSub.fromSubsTitle')}
      </div>
      <div className="subscription-outbounds-desc">{t('pages.xray.outboundSub.fromSubsDesc')}</div>
      <div className="subscription-outbounds-filters">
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
    </div>
  );
  const empty = (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={t('pages.xray.outboundSub.noMatchingNodes')}
    />
  );

  if (isMobile) {
    return (
      <div className="subscription-outbounds" style={{ marginTop: 16 }}>
        {header}
        {rows.length === 0 && empty}
        {rows.map((record) => (
          <div key={record.tag || record.key} className="outbound-card">
            <div className="card-head">
              <div className="card-identity">
                <span className="card-num">{record.key + 1}</span>
                {identityCell(record)}
              </div>
              {testButton(record)}
            </div>
            {outboundAddresses(record).length > 0 && addressCell(record)}
            {record.tag && upstreamSelect?.(record.tag)}
            <div className="card-foot">
              {trafficCell(record)}
              <span className="card-test">{latencyCell(record)}</span>
            </div>
          </div>
        ))}
        {pagination}
      </div>
    );
  }

  const columns: ColumnsType<OutboundRow> = [
    {
      title: '#',
      key: 'num',
      align: 'center',
      width: 60,
      render: (_v, record) => <span className="row-index">{record.key + 1}</span>,
    },
    {
      title: t('pages.xray.outbound.tag'),
      key: 'identity',
      align: 'left',
      render: (_v, record) => identityCell(record),
    },
    {
      title: t('pages.inbounds.address'),
      key: 'address',
      align: 'left',
      render: (_v, record) => addressCell(record),
    },
    {
      title: t('pages.inbounds.form.dialerProxy'),
      key: 'upstream',
      render: (_v, record) => record.tag && upstreamSelect?.(record.tag),
    },
    {
      title: t('pages.inbounds.traffic'),
      key: 'traffic',
      align: 'left',
      width: 200,
      render: (_v, record) => trafficCell(record),
    },
    {
      title: t('pages.nodes.latency'),
      key: 'testResult',
      align: 'left',
      width: 140,
      render: (_v, record) => latencyCell(record),
    },
    {
      title: t('check'),
      key: 'test',
      align: 'center',
      width: 80,
      render: (_v, record) => testButton(record),
    },
  ];

  return (
    <div className="subscription-outbounds" style={{ marginTop: 16 }}>
      {header}
      <Table
        columns={columns}
        dataSource={rows}
        rowKey={(r) => r.tag || r.key}
        locale={{ emptyText: empty }}
        pagination={false}
        size="small"
      />
      {pagination}
    </div>
  );
}
