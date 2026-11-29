import { useId, useMemo, useState } from 'react';
import { Form, Input, Modal } from 'antd';
import { useTranslation } from 'react-i18next';

import OutboundUpstreamSelect, { type upstreamChoices } from './OutboundUpstreamSelect';
import {
  DEFAULT_SOCKS_TAG_TEMPLATE,
  prepareSocksBatch,
  type SocksBatchOutbound,
} from './socks-batch';

interface Props {
  existingTags: ReadonlySet<string>;
  choices: ReturnType<typeof upstreamChoices>;
  onAdd: (outbounds: SocksBatchOutbound[], parent?: string) => void;
  onCancel: () => void;
}

export default function SocksBatchModal({ existingTags, choices, onAdd, onCancel }: Props) {
  const { t } = useTranslation();
  const id = useId();
  const [links, setLinks] = useState('');
  const [template, setTemplate] = useState(DEFAULT_SOCKS_TAG_TEMPLATE);
  const [parent, setParent] = useState<string>();
  const [batchTime] = useState(() => new Date());
  const { outbounds, errors, invalidTemplate } = useMemo(
    () => prepareSocksBatch(links, template, batchTime, existingTags),
    [links, template, batchTime, existingTags],
  );
  const missingParent = !!parent && !choices.has(parent);
  const ready = outbounds.length > 0 && !invalidTemplate && !errors.length && !missingParent;
  const title = t('pages.xray.socksBatch.title');
  return (
    <Modal
      open
      centered
      className="outbound-scroll-modal"
      width={580}
      title={title}
      okText={t('add')}
      cancelText={t('cancel')}
      okButtonProps={{ disabled: !ready }}
      onOk={() => {
        if (ready) onAdd(outbounds, parent);
      }}
      onCancel={onCancel}
    >
      <Form layout="vertical" component="div">
        <Form.Item
          label={t('pages.xray.socksBatch.links')}
          htmlFor={id + '-links'}
          validateStatus={errors.length ? 'error' : undefined}
          help={
            errors.length > 0 && (
              <ul className="socks-batch-errors" role="alert">
                {errors.map(({ line, reason }) => (
                  <li key={line}>
                    {t('pages.xray.socksBatch.lineError', { line, reason: t(reason) })}
                  </li>
                ))}
              </ul>
            )
          }
        >
          <Input.TextArea
            id={id + '-links'}
            rows={5}
            autoComplete="off"
            spellCheck={false}
            value={links}
            placeholder={'socks5://user:pass@host:1080\nsocks5h://user:pass@host:1080'}
            onChange={(event) => setLinks(event.target.value)}
          />
        </Form.Item>
        <Form.Item
          label={t('pages.xray.socksBatch.template')}
          htmlFor={id + '-template'}
          validateStatus={invalidTemplate ? 'error' : undefined}
          help={invalidTemplate && t('pages.xray.socksBatch.invalidTemplate')}
          extra={
            '{date} (YYMMDD) · {time} (hhmmss) · {seq} (001) · {seq:4} (0001) · {host} · {port} · {user} · {scheme}'
          }
        >
          <Input
            id={id + '-template'}
            value={template}
            spellCheck={false}
            onChange={(event) => setTemplate(event.target.value)}
          />
        </Form.Item>
        <Form.Item
          label={t('pages.inbounds.form.dialerProxy')}
          htmlFor={id + '-parent'}
          validateStatus={missingParent ? 'error' : undefined}
          help={missingParent && t('pages.xray.outboundForm.dialerProxyMissing')}
        >
          <OutboundUpstreamSelect
            id={id + '-parent'}
            tag=""
            label={title}
            current={parent}
            choices={choices}
            onChange={setParent}
          />
        </Form.Item>
      </Form>
      {outbounds.length > 0 && (
        <div>
          <span>{t('pages.xray.socksBatch.preview', { count: outbounds.length })}</span>
          <ul className="socks-batch-tags">
            {outbounds.map(({ tag }) => (
              <li key={tag}>
                <code>{tag}</code>
              </li>
            ))}
          </ul>
        </div>
      )}
    </Modal>
  );
}
