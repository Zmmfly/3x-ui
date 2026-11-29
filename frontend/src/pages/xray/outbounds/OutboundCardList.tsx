import { useId, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Dropdown, Tag, Tooltip } from 'antd';
import {
  RetweetOutlined,
  MoreOutlined,
  EditOutlined,
  ArrowDownOutlined,
  ArrowUpOutlined,
  DeleteOutlined,
  VerticalAlignTopOutlined,
  ThunderboltOutlined,
  LoadingOutlined,
  ExportOutlined,
  EyeInvisibleOutlined,
  EyeOutlined,
} from '@ant-design/icons';

import { SizeFormatter } from '@/utils';
import { activateOnKey } from '@/utils/a11y';
import type {
  OutboundTestMode,
  OutboundTestState,
  OutboundTrafficRow,
} from '@/hooks/useXraySetting';

import type { OutboundRow } from './outbounds-tab-types';
import CountryPill from './CountryPill';
import TestResultPopover from './TestResultPopover';
import {
  countryFlag,
  countryName,
  hasStreamTags,
  isTesting,
  isUntestable,
  outboundAddresses,
  showSecurity,
  testModeLabel,
  testResult,
  trafficFor,
} from './outbounds-tab-helpers';

interface OutboundCardListProps {
  renderUpstream: (row: OutboundRow) => ReactNode;
  modeForRow: (row: OutboundRow) => OutboundTestMode;
  rows: OutboundRow[];
  testMode: OutboundTestMode;
  outboundsTraffic: OutboundTrafficRow[];
  outboundTestStates: Record<number, OutboundTestState>;
  setFirst: (idx: number) => void;
  moveUp: (idx: number) => void;
  moveDown: (idx: number) => void;
  openEdit: (idx: number) => void;
  onResetTraffic: (tag: string) => void;
  confirmDelete: (idx: number) => void;
  onTest: (index: number, mode: string) => void;
}

export default function OutboundCardList({
  renderUpstream,
  modeForRow,
  rows,
  testMode,
  outboundsTraffic,
  outboundTestStates,
  setFirst,
  moveUp,
  moveDown,
  openEdit,
  onResetTraffic,
  confirmDelete,
  onTest,
}: OutboundCardListProps) {
  const { t, i18n } = useTranslation();
  const titleId = useId();
  const [showAllEgress, setShowAllEgress] = useState(false);
  const [showEgressIp, setShowEgressIp] = useState<Record<string, boolean>>({});

  const setCardEgressVisible = (key: string, visible: boolean) => {
    setShowEgressIp((prev) => ({ ...prev, [key]: visible }));
  };

  const renderEgress = (testKey: number, rowKey: string) => {
    const result = testResult(outboundTestStates, testKey);
    const egress = result?.egress;
    const isEgressVisible = showEgressIp[rowKey] ?? showAllEgress;
    const flag = countryFlag(egress?.country);
    const name = countryName(egress?.country, i18n.language);
    const addresses = [
      egress?.ipv4 ? { label: 'v4', value: egress.ipv4 } : null,
      egress?.ipv6 ? { label: 'v6', value: egress.ipv6 } : null,
    ].filter((item): item is { label: string; value: string } => Boolean(item));

    if (!egress || (addresses.length === 0 && !egress.country)) {
      return null;
    }

    return (
      <div className="card-egress">
        <div className="card-egress-row">
          <span>{t('pages.xray.outbound.egress')}:</span>
          <Tooltip title={t('pages.index.toggleIpVisibility')}>
            {isEgressVisible ? (
              <EyeOutlined
                className="ip-toggle-icon"
                role="button"
                tabIndex={0}
                aria-label={t('pages.index.toggleIpVisibility')}
                onClick={() => setCardEgressVisible(rowKey, false)}
                onKeyDown={activateOnKey(() => setCardEgressVisible(rowKey, false))}
              />
            ) : (
              <EyeInvisibleOutlined
                className="ip-toggle-icon"
                role="button"
                tabIndex={0}
                aria-label={t('pages.index.toggleIpVisibility')}
                onClick={() => setCardEgressVisible(rowKey, true)}
                onKeyDown={activateOnKey(() => setCardEgressVisible(rowKey, true))}
              />
            )}
          </Tooltip>
          {egress.country && (
            <Tooltip
              title={egress.warp ? `Cloudflare trace · WARP ${egress.warp}` : 'Cloudflare trace'}
            >
              <span>
                <CountryPill flag={flag} name={name || egress.country} warp={egress.warp} />
              </span>
            </Tooltip>
          )}
        </div>
        {addresses.map((addr) => (
          <Tooltip key={addr.label} title={addr.value}>
            <div className="card-egress-row">
              <span className="egress-family">{addr.label}:</span>
              <span
                className={
                  isEgressVisible ? 'address-visible egress-ip' : 'address-hidden egress-ip'
                }
              >
                {addr.value}
              </span>
            </div>
          </Tooltip>
        ))}
      </div>
    );
  };

  function upstreamField(row: OutboundRow) {
    const control = renderUpstream(row);
    return (
      control && (
        <div className="outbound-card-upstream">
          <span>{t('pages.inbounds.form.dialerProxy')}</span>
          {control}
        </div>
      )
    );
  }

  return (
    <section aria-labelledby={titleId}>
      <div className="outbound-pool-heading">
        <h3 id={titleId}>3x-ui · {t('pages.xray.Outbounds')}</h3>
        {rows.some((row) => {
          const egress = testResult(outboundTestStates, row.key)?.egress;
          return egress?.ipv4 || egress?.ipv6;
        }) && (
          <Tooltip title={t('pages.index.toggleIpVisibility')}>
            <Button
              size="small"
              type="text"
              aria-label={t('pages.index.toggleIpVisibility')}
              aria-pressed={showAllEgress}
              icon={
                showAllEgress ? <EyeOutlined aria-hidden /> : <EyeInvisibleOutlined aria-hidden />
              }
              onClick={() => {
                setShowAllEgress(!showAllEgress);
                setShowEgressIp({});
              }}
            />
          </Tooltip>
        )}
      </div>
      {rows.length === 0 ? (
        <div className="card-empty">
          <ExportOutlined style={{ fontSize: 32, marginBottom: 8 }} aria-hidden="true" />
          <div>{t('noData')}</div>
        </div>
      ) : (
        <ul className="manual-outbound-grid">
          {rows.map((record, index) => {
            const addresses = outboundAddresses(record);
            const traffic = trafficFor(outboundsTraffic, record);
            const result = testResult(outboundTestStates, record.key);
            const testing = isTesting(outboundTestStates, record.key);
            return (
              <li key={record.tag || record.key} className="outbound-card">
                <div className="card-head">
                  <div className="identity-cell">
                    <div className="manual-outbound-name">
                      <span className="card-num">{index + 1}</span>
                      <span className="tag-name" title={record.tag}>
                        {record.tag || '—'}
                      </span>
                    </div>
                    <div className="protocol-line">
                      <Tag color="green">{record.protocol}</Tag>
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
                  <div className="manual-outbound-actions">
                    <Button
                      shape="circle"
                      size="small"
                      icon={<EditOutlined aria-hidden />}
                      aria-label={t('edit')}
                      title={t('edit')}
                      onClick={() => openEdit(index)}
                    />
                    <Dropdown
                      trigger={['click']}
                      menu={{
                        items: [
                          ...(index > 0
                            ? [
                                {
                                  key: 'top',
                                  label: (
                                    <>
                                      <VerticalAlignTopOutlined aria-hidden />{' '}
                                      {t('pages.xray.outbound.moveToTop')}
                                    </>
                                  ),
                                  onClick: () => setFirst(index),
                                },
                              ]
                            : []),
                          {
                            key: 'up',
                            icon: <ArrowUpOutlined aria-hidden />,
                            label: t('pages.inbounds.form.moveUp'),
                            disabled: index === 0,
                            onClick: () => moveUp(index),
                          },
                          {
                            key: 'down',
                            icon: <ArrowDownOutlined aria-hidden />,
                            label: t('pages.inbounds.form.moveDown'),
                            disabled: index === rows.length - 1,
                            onClick: () => moveDown(index),
                          },
                          {
                            key: 'reset',
                            label: (
                              <>
                                <RetweetOutlined aria-hidden /> {t('pages.inbounds.resetTraffic')}
                              </>
                            ),
                            onClick: () => onResetTraffic(record.tag || ''),
                          },
                          {
                            key: 'del',
                            danger: true,
                            label: (
                              <>
                                <DeleteOutlined aria-hidden /> {t('delete')}
                              </>
                            ),
                            onClick: () => confirmDelete(index),
                          },
                        ],
                      }}
                    >
                      <Button
                        shape="circle"
                        size="small"
                        icon={<MoreOutlined aria-hidden />}
                        aria-label={t('more')}
                      />
                    </Dropdown>
                  </div>
                </div>
                {addresses.length > 0 && (
                  <div className="address-list">
                    {addresses.map((addr) => (
                      <Tooltip key={addr} title={addr}>
                        <span className="address-pill">{addr}</span>
                      </Tooltip>
                    ))}
                  </div>
                )}
                {renderEgress(record.key, record.tag || String(record.key))}
                <div className="manual-outbound-controls">
                  {upstreamField(record)}
                  <div className="card-foot">
                    <span className="traffic-up">↑ {SizeFormatter.sizeFormat(traffic.up)}</span>
                    <span className="traffic-down">↓ {SizeFormatter.sizeFormat(traffic.down)}</span>
                    <span className="card-test">
                      {result ? (
                        <TestResultPopover result={result} />
                      ) : testing ? (
                        <LoadingOutlined aria-label={t('loading')} />
                      ) : null}
                      <Tooltip
                        title={
                          <>
                            <div>
                              {t('check')} ({testModeLabel(modeForRow(record), t)})
                            </div>
                            {!result?.egress && !isUntestable(record) && (
                              <div>{t('pages.xray.outbound.egressHint')}</div>
                            )}
                          </>
                        }
                      >
                        <Button
                          type="primary"
                          shape="circle"
                          size="small"
                          loading={testing}
                          disabled={isUntestable(record) || testing}
                          icon={<ThunderboltOutlined aria-hidden />}
                          aria-label={t('check')}
                          onClick={() => onTest(record.key, testMode)}
                        />
                      </Tooltip>
                    </span>
                  </div>
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
