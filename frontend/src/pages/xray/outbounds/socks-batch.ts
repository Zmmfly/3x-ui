import dayjs from 'dayjs';

import { parseSocks5Link, socks5LinkToOutbound } from '@/lib/xray/outbound-link-parser';
import { isBalancerLoopbackTag } from '../balancers/balancer-loopback';

export const DEFAULT_SOCKS_TAG_TEMPLATE = '{date}-{time}-{seq}';
const variable = /\{(date|time(?::hhmmss)?|seq(?::[1-9]\d?)?|host|port|user|scheme)\}/g;

export type SocksBatchOutbound = ReturnType<typeof socks5LinkToOutbound> & { tag: string };
interface LineError {
  line: number;
  reason:
    | 'pages.xray.outboundForm.socks5LinkInvalid'
    | 'pages.xray.outboundForm.tagRequired'
    | 'pages.xray.outboundForm.tagDuplicate'
    | 'pages.xray.balancer.reservedPrefix';
}

export function prepareSocksBatch(
  links: string,
  template: string,
  batchTime: Date,
  existingTags: ReadonlySet<string>,
) {
  const format = template.trim();
  const invalidTemplate = !format || /[{}]/.test(format.replace(variable, ''));
  const outbounds: SocksBatchOutbound[] = [];
  const errors: LineError[] = [];
  if (invalidTemplate) return { outbounds, errors, invalidTemplate };

  const clock = dayjs(batchTime);
  const time = clock.format('HHmmss');
  const stamp = {
    date: clock.format('YYMMDD'),
    time,
    'time:hhmmss': time,
  };
  const seen = new Set(existingTags);
  let sequence = 0;
  for (const [index, link] of links.split(/\r\n|[\r\n]/).entries()) {
    if (!link.trim()) continue;
    sequence++;
    const line = index + 1;
    const parsed = parseSocks5Link(link);
    if (!parsed) {
      errors.push({ line, reason: 'pages.xray.outboundForm.socks5LinkInvalid' });
      continue;
    }
    const values: Record<string, string> = {
      ...stamp,
      host: parsed.settings.address,
      port: String(parsed.settings.port),
      user: parsed.settings.user,
      scheme: parsed.targetStrategy ? 'socks5h' : 'socks5',
    };
    const tag = format
      .replace(variable, (_, key: string) => {
        if (key.startsWith('seq')) return String(sequence).padStart(Number(key.slice(4) || 3), '0');
        return values[key];
      })
      .trim();
    if (!tag) errors.push({ line, reason: 'pages.xray.outboundForm.tagRequired' });
    else if (isBalancerLoopbackTag(tag))
      errors.push({ line, reason: 'pages.xray.balancer.reservedPrefix' });
    else if (seen.has(tag)) errors.push({ line, reason: 'pages.xray.outboundForm.tagDuplicate' });
    else {
      seen.add(tag);
      outbounds.push({ ...socks5LinkToOutbound(parsed), tag });
    }
  }
  return { outbounds, errors, invalidTemplate };
}
