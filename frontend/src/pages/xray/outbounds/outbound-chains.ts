import type { XraySettingsValue } from '@/hooks/useXraySetting';

type ChainOutbound = {
  tag?: unknown;
  streamSettings?: {
    sockopt?: { dialerProxy?: string; [key: string]: unknown };
    [key: string]: unknown;
  };
};

export function outboundRef(tag: string, refs: Record<string, string> = {}) {
  return Object.hasOwn(refs, tag) ? refs[tag] : `out:${tag}`;
}

export function displayOutboundRef(ref: string, refs: Record<string, string> = {}) {
  return ref.startsWith('out:')
    ? ref.slice(4)
    : (Object.keys(refs).find((tag) => refs[tag] === ref) ?? ref);
}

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
  const copy = structuredClone(source) as ChainOutbound;
  ((copy.streamSettings ??= {}).sockopt ??= {}).dialerProxy = displayOutboundRef(ref, refs);
  return copy as Record<string, unknown>;
}

export function storeManualUpstream(
  template: XraySettingsValue,
  source: Record<string, unknown>,
  refs: Record<string, string> = {},
) {
  const child = outboundRef(String(source.tag), refs);
  const sockopt = (source as ChainOutbound).streamSettings?.sockopt;
  const selected = sockopt?.dialerProxy;
  if (!selected || !sockopt) {
    setUpstream(template, child);
    return source;
  }
  const previous = template.xuiOutboundChains?.[child];
  const ref =
    previous && displayOutboundRef(previous, refs) === selected
      ? previous
      : outboundRef(selected, refs);
  setUpstream(template, child, ref);
  // The editable native config also serves raw exports and unsaved HTTP probes.
  return source;
}
