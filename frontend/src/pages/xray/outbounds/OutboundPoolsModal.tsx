import { useState } from 'react';
import {
  Alert,
  Button,
  Empty,
  Form,
  Input,
  InputNumber,
  Modal,
  Pagination,
  Popconfirm,
  Select,
  Space,
  Spin,
  Switch,
  Tabs,
} from 'antd';
import {
  DeleteOutlined,
  DownOutlined,
  EditOutlined,
  PlusOutlined,
  ReloadOutlined,
} from '@ant-design/icons';
import { useForm, useWatch } from 'react-hook-form';
import { useTranslation } from 'react-i18next';

import { useOutboundPools } from '@/api/queries/useOutboundPools';
import { selectTagRender } from '@/components/form';
import { FormField, rhfZodValidate } from '@/components/form/rhf';
import {
  PoolFormSchema,
  PoolPolicySchema,
  type OutboundPool,
  type PoolFormValues,
  type PoolPolicy,
  type PoolState,
} from '@/schemas/outboundPool';
import { countryFlag, countryName } from './outbounds-tab-helpers';
import PoolHealthCards from './PoolHealthCards';

function PoolEditor({
  pool,
  nodes,
  onCancel,
  onSave,
  saving,
}: {
  pool: OutboundPool | null;
  nodes: PoolState['nodes'];
  onCancel: () => void;
  onSave: (values: PoolFormValues) => void;
  saving: boolean;
}) {
  const { t } = useTranslation();
  const { control, handleSubmit } = useForm<PoolFormValues>({
    defaultValues: { name: pool?.name ?? '', members: pool?.members ?? [] },
  });
  return (
    <Modal
      open
      centered
      className="outbound-scroll-modal"
      title={pool ? t('pages.xray.outboundPools.edit') : t('pages.xray.outboundPools.create')}
      onOk={handleSubmit((values) => onSave(PoolFormSchema.parse(values)))}
      onCancel={onCancel}
      confirmLoading={saving}
      okText={t('save')}
      cancelText={t('cancel')}
      mask={{ closable: false }}
    >
      <Form layout="vertical">
        <FormField
          control={control}
          name="name"
          required
          label={t('pages.groups.name')}
          rules={{ validate: rhfZodValidate(PoolFormSchema.shape.name) }}
        >
          <Input autoFocus />
        </FormField>
        <FormField
          control={control}
          name="members"
          required
          label={t('pages.xray.Outbounds')}
          rules={{ validate: rhfZodValidate(PoolFormSchema.shape.members) }}
        >
          <Select
            mode="multiple"
            tagRender={selectTagRender}
            showSearch={{ optionFilterProp: 'label' }}
            options={nodes.map(({ tag }) => ({ value: tag, label: tag }))}
          />
        </FormField>
      </Form>
    </Modal>
  );
}

function PolicyForm({
  policy,
  subscriptions,
  onSave,
  saving,
}: {
  policy: PoolPolicy;
  subscriptions: PoolState['subscriptions'];
  saving: boolean;
  onSave: (values: PoolPolicy) => Promise<boolean>;
}) {
  const { t } = useTranslation();
  const {
    control,
    handleSubmit,
    reset,
    formState: { isDirty },
  } = useForm<PoolPolicy>({ values: policy, resetOptions: { keepDirtyValues: true } });
  const auto = useWatch({ control, name: 'autoRegion' });
  async function save(values: PoolPolicy) {
    if (await onSave(values)) reset(values);
  }
  return (
    <Form layout="vertical" onFinish={handleSubmit(save)}>
      <FormField
        control={control}
        name="probeInterval"
        label={t('pages.xray.observatory.probeInterval')}
        required
        rules={{ validate: rhfZodValidate(PoolPolicySchema.shape.probeInterval) }}
      >
        <InputNumber precision={0} min={5} max={9_223_372_036} suffix={t('pages.xray.seconds')} />
      </FormField>
      <FormField
        control={control}
        name="autoRegion"
        label={t('pages.xray.outboundPools.autoRegion')}
        valueProp="checked"
      >
        <Switch />
      </FormField>
      {auto && (
        <FormField
          control={control}
          name="subscriptionIds"
          label={t('pages.xray.outboundPools.sources')}
        >
          <Select
            mode="multiple"
            allowClear
            tagRender={selectTagRender}
            showSearch={{ optionFilterProp: 'label' }}
            placeholder={t('pages.xray.outboundPools.allSources')}
            options={subscriptions.map(({ id, remark }) => ({
              value: id,
              label: remark || '#' + id,
            }))}
          />
        </FormField>
      )}
      <Button type="primary" htmlType="submit" loading={saving} disabled={!isDirty}>
        {t('save')}
      </Button>
    </Form>
  );
}

function PoolGroups({
  state,
  onCreate,
  onEdit,
  onDelete,
}: {
  state: PoolState;
  onCreate: () => void;
  onEdit: (pool: OutboundPool) => void;
  onDelete: (id: number) => Promise<unknown>;
}) {
  const { t, i18n } = useTranslation();
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(10);
  const [expanded, setExpanded] = useState<Set<number>>(() => new Set());
  const current = Math.min(page, Math.max(1, Math.ceil(state.pools.length / pageSize)));
  const start = (current - 1) * pageSize;
  function toggle(id: number) {
    setExpanded((previous) => {
      const next = new Set(previous);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }
  return (
    <div className="outbound-pool-groups">
      <Button type="primary" icon={<PlusOutlined aria-hidden />} onClick={onCreate}>
        {t('pages.xray.outboundPools.create')}
      </Button>
      {state.pools.length ? (
        <ul className="pool-group-list" aria-label={t('menu.groups')}>
          {state.pools.slice(start, start + pageSize).map((pool) => {
            const isOpen = expanded.has(pool.id);
            const name = countryName(pool.region ?? undefined, i18n.language) || pool.name;
            const panelId = 'outbound-pool-members-' + pool.id;
            return (
              <li key={pool.id} className="pool-group-card">
                <div className="pool-group-head">
                  <button
                    type="button"
                    className="pool-group-toggle"
                    aria-expanded={isOpen}
                    aria-controls={isOpen ? panelId : undefined}
                    onClick={() => toggle(pool.id)}
                  >
                    <DownOutlined aria-hidden className="pool-group-chevron" />
                    <span className="pool-group-identity">
                      <strong dir="auto">
                        {pool.region && <span aria-hidden>{countryFlag(pool.region)} </span>}
                        {name}
                      </strong>
                      <code dir="ltr">{pool.tag}</code>
                    </span>
                    <span className="pool-group-count">
                      {t('pages.xray.Outbounds')} {pool.members.length}
                    </span>
                  </button>
                  {!pool.region && (
                    <Space size={4} className="pool-group-actions">
                      <Button
                        size="small"
                        icon={<EditOutlined aria-hidden />}
                        aria-label={t('edit')}
                        onClick={() => onEdit(pool)}
                      />
                      <Popconfirm
                        title={t('removeItem', { item: pool.name })}
                        okText={t('delete')}
                        cancelText={t('cancel')}
                        onConfirm={() => onDelete(pool.id)}
                      >
                        <Button
                          size="small"
                          icon={<DeleteOutlined aria-hidden />}
                          danger
                          aria-label={t('delete')}
                        />
                      </Popconfirm>
                    </Space>
                  )}
                </div>
                {isOpen && (
                  <div id={panelId} className="pool-group-members">
                    <PoolHealthCards
                      state={state}
                      tags={pool.members}
                      weights={pool.weights ?? {}}
                    />
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      ) : (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('noData')} />
      )}
      <Pagination
        size="small"
        align="end"
        current={current}
        pageSize={pageSize}
        total={state.pools.length}
        showLessItems
        hideOnSinglePage
        onChange={(next, size) => {
          setPage(next);
          setPageSize(size);
        }}
      />
    </div>
  );
}

export default function OutboundPoolsModal({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation();
  const { query, mutation } = useOutboundPools();
  const [editor, setEditor] = useState<OutboundPool | null | undefined>(undefined);
  const state = query.data;
  if (state && editor !== undefined) {
    return (
      <PoolEditor
        pool={editor}
        nodes={state.nodes}
        onCancel={() => setEditor(undefined)}
        saving={mutation.isPending}
        onSave={async (values) => {
          if ((await mutation.mutateAsync({ action: 'save', id: editor?.id, values })).success)
            setEditor(undefined);
        }}
      />
    );
  }
  const monitored = new Set<string>();
  if (state) {
    for (const pool of state.pools) for (const tag of pool.members) monitored.add(tag);
    if (state.policy.autoRegion) {
      const ids = new Set(state.policy.subscriptionIds);
      for (const node of state.nodes)
        if (!ids.size || ids.has(node.subscriptionId)) monitored.add(node.tag);
    }
  }
  return (
    <Modal
      open
      centered
      className="outbound-scroll-modal"
      title={t('pages.xray.outboundPools.title')}
      onCancel={onClose}
      footer={null}
      width={1000}
    >
      {query.error && (
        <Alert type="error" showIcon title={query.error.message || t('somethingWentWrong')} />
      )}
      {query.isLoading && <Spin />}
      {state && (
        <Tabs
          renderTabBar={(props, TabBar) => (
            <div className="outbound-pool-tabs-toolbar">
              <TabBar {...props} />
              <Button
                icon={<ReloadOutlined aria-hidden />}
                aria-label={t('refresh')}
                loading={query.isFetching}
                onClick={() => void query.refetch()}
              />
            </div>
          )}
          items={[
            {
              key: 'groups',
              label: t('menu.groups'),
              children: (
                <PoolGroups
                  state={state}
                  onCreate={() => setEditor(null)}
                  onEdit={setEditor}
                  onDelete={(id) => mutation.mutateAsync({ action: 'delete', id })}
                />
              ),
            },
            {
              key: 'health',
              label: t('pages.xray.outboundPools.health'),
              children: <PoolHealthCards state={state} tags={[...monitored]} />,
            },
            {
              key: 'policy',
              label: t('pages.xray.outboundPools.settings'),
              children: (
                <PolicyForm
                  policy={state.policy}
                  subscriptions={state.subscriptions}
                  saving={mutation.isPending}
                  onSave={async (values) =>
                    (await mutation.mutateAsync({ action: 'policy', values })).success
                  }
                />
              ),
            },
          ]}
        />
      )}
      {query.isError && !state && (
        <Button onClick={() => void query.refetch()}>{t('refresh')}</Button>
      )}
    </Modal>
  );
}
