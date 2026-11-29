import type { XraySettingsValue } from '@/hooks/useXraySetting';
import {
  displayOutboundRef,
  nativeUpstream,
  outboundRef,
  withNativeUpstream,
} from '@/lib/xray/outbound-upstream';
export { outboundRef } from '@/lib/xray/outbound-upstream';

export function setUpstream(template: XraySettingsValue, child: string, parent?: string) {
  if (parent) {
    (template.xuiOutboundChains ??= {})[child] = parent;
  } else if (template.xuiOutboundChains) {
    delete template.xuiOutboundChains[child];
    if (!Object.keys(template.xuiOutboundChains).length) delete template.xuiOutboundChains;
  }
}

export function editableOutbound(
  source: Record<string, unknown>,
  template: XraySettingsValue | null,
  refs: Record<string, string> = {},
) {
  const ref = template?.xuiOutboundChains?.[outboundRef(String(source.tag), refs)];
  if (!ref) return source;
  return withNativeUpstream(source, displayOutboundRef(ref, refs));
}

export function manualUpstream(
  source: { tag?: string; streamSettings?: unknown },
  template: XraySettingsValue | null,
  refs: Record<string, string> = {},
) {
  const saved = template?.xuiOutboundChains?.[outboundRef(source.tag ?? '', refs)];
  const legacy = nativeUpstream(source);
  return saved ?? (legacy ? outboundRef(legacy, refs) : undefined);
}

export function setManualUpstream(
  template: XraySettingsValue,
  source: Record<string, unknown>,
  parent?: string,
  refs?: Record<string, string>,
) {
  setUpstream(template, outboundRef(String(source.tag), refs), parent);
  return withNativeUpstream(source, parent ? displayOutboundRef(parent, refs) : undefined);
}
