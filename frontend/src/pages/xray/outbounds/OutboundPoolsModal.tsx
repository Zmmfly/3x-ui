import { useState } from 'react';
import {
  Alert,
  Button,
  Form,
  Input,
  InputNumber,
  Modal,
  Popconfirm,
  Select,
  Space,
  Spin,
  Switch,
  Table,
  Tabs,
} from 'antd';
import { DeleteOutlined, EditOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons';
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
import { countryName } from './outbounds-tab-helpers';
import PoolHealthTable from './PoolHealthTable';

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

export default function OutboundPoolsModal({ onClose }: { onClose: () => void }) {
  const { t, i18n } = useTranslation();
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
          tabBarExtraContent={
            <Button
              icon={<ReloadOutlined aria-hidden />}
              aria-label={t('refresh')}
              loading={query.isFetching}
              onClick={() => void query.refetch()}
            />
          }
          items={[
            {
              key: 'groups',
              label: t('menu.groups'),
              children: (
                <Space orientation="vertical" style={{ width: '100%' }}>
                  <Button
                    type="primary"
                    icon={<PlusOutlined aria-hidden />}
                    onClick={() => setEditor(null)}
                  >
                    {t('pages.xray.outboundPools.create')}
                  </Button>
                  <Table<OutboundPool>
                    size="small"
                    rowKey="id"
                    dataSource={state.pools}
                    pagination={{ hideOnSinglePage: true }}
                    expandable={{
                      expandedRowRender: (pool) => (
                        <PoolHealthTable
                          state={state}
                          tags={pool.members}
                          weights={pool.weights ?? {}}
                        />
                      ),
                    }}
                    columns={[
                      {
                        title: t('pages.groups.name'),
                        key: 'name',
                        render: (_, pool) => (
                          <Space orientation="vertical" size={0}>
                            <span>
                              {pool.region ? countryName(pool.region, i18n.language) : pool.name}
                            </span>
                            <code>{pool.tag}</code>
                          </Space>
                        ),
                      },
                      {
                        title: t('pages.xray.Outbounds'),
                        key: 'members',
                        render: (_, pool) => pool.members.length,
                      },
                      {
                        title: t('pages.xray.outbound.country'),
                        key: 'region',
                        render: (_, pool) => pool.region || '—',
                      },
                      {
                        title: t('pages.clients.actions'),
                        key: 'actions',
                        render: (_, pool) =>
                          !pool.region && (
                            <Space size="small">
                              <Button
                                icon={<EditOutlined aria-hidden />}
                                aria-label={t('edit')}
                                onClick={() => setEditor(pool)}
                              />
                              <Popconfirm
                                title={t('removeItem', { item: pool.name })}
                                okText={t('delete')}
                                cancelText={t('cancel')}
                                onConfirm={() =>
                                  mutation.mutateAsync({ action: 'delete', id: pool.id })
                                }
                              >
                                <Button
                                  icon={<DeleteOutlined aria-hidden />}
                                  danger
                                  aria-label={t('delete')}
                                />
                              </Popconfirm>
                            </Space>
                          ),
                      },
                    ]}
                  />
                </Space>
              ),
            },
            {
              key: 'health',
              label: t('pages.xray.outboundPools.health'),
              children: <PoolHealthTable state={state} tags={[...monitored]} />,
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
