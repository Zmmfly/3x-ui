import { useId } from 'react';
import { useTranslation } from 'react-i18next';
import { Form, Input } from 'antd';
import { useController, useFormContext } from 'react-hook-form';

import { FormField } from '@/components/form/rhf';
import { parseSocks5Link } from '@/lib/xray/outbound-link-parser';
import type { OutboundFormValues } from '@/schemas/forms/outbound-form';

export function SocksLinkField() {
  const { t } = useTranslation();
  const id = useId();
  const { control, setValue } = useFormContext<
    Extract<OutboundFormValues, { protocol: 'socks' }> & { socks5Link: string }
  >();
  const { field, fieldState } = useController({
    control,
    name: 'socks5Link',
    defaultValue: '',
    shouldUnregister: true,
    rules: { validate: (value) => !value?.trim() || parseSocks5Link(value) !== null },
  });
  function onChange(link: string) {
    setValue('socks5Link', link, { shouldValidate: true });
    const parsed = parseSocks5Link(link);
    if (!parsed) return;
    setValue('settings', parsed.settings, { shouldDirty: true, shouldValidate: true });
    if (parsed.targetStrategy)
      setValue('targetStrategy', parsed.targetStrategy, { shouldDirty: true });
  }
  return (
    <Form.Item
      htmlFor={id}
      label={t('pages.xray.outboundForm.socks5Link')}
      validateStatus={fieldState.invalid ? 'error' : undefined}
      help={
        fieldState.invalid ? (
          <span id={`${id}-error`}>{t('pages.xray.outboundForm.socks5LinkInvalid')}</span>
        ) : undefined
      }
    >
      <Input.Password
        {...field}
        id={id}
        value={field.value ?? ''}
        placeholder="socks5h://user:pass@host:1080"
        autoComplete="off"
        spellCheck={false}
        aria-invalid={fieldState.invalid}
        aria-describedby={fieldState.invalid ? `${id}-error` : undefined}
        onChange={(event) => onChange(event.target.value)}
      />
    </Form.Item>
  );
}

export default function SocksFields() {
  const { t } = useTranslation();
  return (
    <>
      <FormField label={t('username')} name={['settings', 'user']}>
        <Input />
      </FormField>
      <FormField label={t('password')} name={['settings', 'pass']}>
        <Input />
      </FormField>
    </>
  );
}
