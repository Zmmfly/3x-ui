import { useState } from 'react';
import { Input, Space, Table, Tag, Tooltip } from 'antd';
import { useTranslation } from 'react-i18next';

import type { OutboundPool, PoolState } from '@/schemas/outboundPool';
import { IntlUtil, SizeFormatter } from '@/utils';
import { countryName } from './outbounds-tab-helpers';

interface Props {
  tags: string[];
  state: PoolState;
  weights?: OutboundPool['weights'];
}

export default function PoolHealthTable({ tags, state, weights }: Props) {
  const { t, i18n } = useTranslation();
  const [search, setSearch] = useState('');
  const available = new Set(state.nodes.map((node) => node.tag));
  const rows = tags
    .filter((tag) => tag.toLowerCase().includes(search.toLowerCase()))
    .map((tag) => ({
      tag,
      health: state.health[tag],
      weight: weights?.[tag],
      available: available.has(tag),
    }));
  type Row = (typeof rows)[number];
  return (
    <Space orientation="vertical" style={{ width: '100%' }}>
      {tags.length > 10 && (
        <Input.Search
          aria-label={t('search')}
          placeholder={t('search')}
          allowClear
          value={search}
          onChange={(event) => setSearch(event.target.value)}
        />
      )}
      <Table<Row>
        size="small"
        rowKey="tag"
        dataSource={rows}
        pagination={{ pageSize: 10, hideOnSinglePage: true, showSizeChanger: false }}
        scroll={{ x: 1000 }}
        columns={[
          { title: t('pages.xray.outbound.tag'), dataIndex: 'tag' },
          {
            title: t('status'),
            key: 'status',
            render: (_, { available, health }) => {
              if (!available) return <Tag>{t('disabled')}</Tag>;
              if (!health?.checkedAt) return <Tag>{t('pages.xray.outboundPools.pending')}</Tag>;
              return (
                <Tag color={health.healthy ? 'success' : 'error'}>
                  {health.healthy ? t('online') : t('offline')}
                </Tag>
              );
            },
          },
          {
            title: t('pages.inbounds.form.scanLatency'),
            key: 'delay',
            render: (_, { health }) =>
              health?.checkedAt && health.healthy ? Math.round(health.delayMs) + ' ms' : '—',
          },
          {
            title: t('pages.xray.outboundPools.stability'),
            key: 'stability',
            render: (_, { health }) =>
              health?.checkedAt ? (
                <Tooltip
                  title={
                    t('pages.xray.outboundPools.jitter') + ' ' + Math.round(health.jitterMs) + ' ms'
                  }
                >
                  {Math.round(health.stability * 100)}%
                </Tooltip>
              ) : (
                '—'
              ),
          },
          {
            title: t('pages.xray.outboundPools.trafficRate'),
            key: 'load',
            render: (_, { health }) =>
              health?.checkedAt ? SizeFormatter.speedFormat(health.loadBps) : '—',
          },
          ...(weights != null
            ? [
                {
                  title: t('pages.xray.outboundPools.weight'),
                  key: 'weight',
                  render: (_: unknown, row: Row) => row.weight ?? 0,
                },
              ]
            : []),
          {
            title: t('pages.xray.outbound.egress'),
            key: 'egress',
            render: (_, { health }) =>
              health?.ipv4 || health?.ipv6 ? (
                <Tooltip
                  title={
                    health.geoUpdatedAt
                      ? t('pages.xray.outboundPools.geoTime') +
                        ' ' +
                        IntlUtil.formatDate(health.geoUpdatedAt)
                      : undefined
                  }
                >
                  <Space orientation="vertical" size={0}>
                    {health.country && <span>{countryName(health.country, i18n.language)}</span>}
                    {health.ipv4 && <code>{health.ipv4}</code>}
                    {health.ipv6 && <code>{health.ipv6}</code>}
                  </Space>
                </Tooltip>
              ) : (
                '—'
              ),
          },
          {
            title: t('pages.xray.outboundPools.lastProbe'),
            key: 'time',
            render: (_, { health }) =>
              health?.checkedAt ? IntlUtil.formatDate(health.checkedAt) : '—',
          },
        ]}
      />
    </Space>
  );
}
