import { Select } from 'antd';
import type { SelectProps } from 'antd';
import { useOutboundTagGroups } from '@/api/queries/useOutboundTags';

type Props = Pick<SelectProps<string>, 'id' | 'value' | 'placeholder' | 'onBlur' | 'aria-label'> & {
  onChange?: (tag: string) => void;
};

export default function ClientOutboundSelect({ value, onChange, ...props }: Props) {
  const { data, isFetching } = useOutboundTagGroups();
  return (
    <Select<string>
      {...props}
      style={{ width: '100%' }}
      allowClear
      showSearch={{ optionFilterProp: 'label' }}
      loading={isFetching}
      value={value || undefined}
      options={data?.outbounds.map((tag) => ({ label: tag, value: tag }))}
      onChange={(tag) => onChange?.(tag ?? '')}
    />
  );
}
