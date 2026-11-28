import { Select } from 'antd';
import type { SelectProps } from 'antd';
import { formatOutboundTag } from '@/lib/xray/outbound-tag-label';
import { useOutboundTagGroups } from '@/api/queries/useOutboundTags';

type Props = Pick<SelectProps<string>, 'id' | 'value' | 'placeholder' | 'onBlur' | 'aria-label'> & {
  onChange?: (tag: string) => void;
};

export default function ClientOutboundSelect({ value, onChange, ...props }: Props) {
  const { data, isFetching } = useOutboundTagGroups();
  const poolNames = new Map(data?.poolOptions?.map(({ value, label }) => [value, label]));
  return (
    <Select<string>
      {...props}
      style={{ width: '100%' }}
      allowClear
      showSearch={{ optionFilterProp: 'label' }}
      loading={isFetching}
      value={value || undefined}
      options={data?.outbounds.map((tag) => ({
        label: formatOutboundTag(tag, poolNames.get(tag)),
        value: tag,
      }))}
      onChange={(tag) => onChange?.(tag ?? '')}
    />
  );
}
