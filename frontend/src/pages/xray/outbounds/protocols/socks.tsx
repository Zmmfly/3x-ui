import { useId } from 'react';
import { useTranslation } from 'react-i18next';
import { Form, Input } from 'antd';
import { useController, useFormContext } from 'react-hook-form';

import { FormField } from '@/components/form/rhf';
import { parseSocks5Endpoint } from '@/lib/xray/outbound-link-parser';
import type { SocksOutboundFormSettings } from '@/schemas/forms/outbound-form';

export function SocksLinkField() {
  const { t } = useTranslation();
  const id = useId();
  const { control, setValue } = useFormContext<{
    socks5Link: string;
    settings: SocksOutboundFormSettings;
  }>();
  const { field, fieldState } = useController({
    control,
    name: 'socks5Link',
    defaultValue: '',
    shouldUnregister: true,
    rules: { validate: (value) => !value?.trim() || parseSocks5Endpoint(value) !== null },
  });
  function onChange(link: string) {
    setValue('socks5Link', link, { shouldValidate: true });
    const endpoint = parseSocks5Endpoint(link);
    if (endpoint) setValue('settings', endpoint, { shouldDirty: true, shouldValidate: true });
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
        placeholder="socks5://user:pass@host:1080"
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
