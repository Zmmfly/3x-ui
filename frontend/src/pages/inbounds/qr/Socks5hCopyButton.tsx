import { useTranslation } from 'react-i18next';
import { Button } from 'antd';
import { CopyOutlined } from '@ant-design/icons';

interface Socks5hCopyButtonProps {
  link: string;
  onCopy: (link: string) => void;
}

export default function Socks5hCopyButton({ link, onCopy }: Socks5hCopyButtonProps) {
  const { t } = useTranslation();
  if (!link.startsWith('socks5://')) return null;
  return (
    <Button
      size="small"
      icon={<CopyOutlined aria-hidden />}
      aria-label={`${t('copy')} SOCKS5H`}
      onClick={() => onCopy(link.replace(/^socks5:/, 'socks5h:'))}
    >
      SOCKS5H
    </Button>
  );
}
