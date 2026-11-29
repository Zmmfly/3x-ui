interface WithStream {
  streamSettings?: unknown;
}

type Stream = {
  sockopt?: { dialerProxy?: string; [key: string]: unknown };
  [key: string]: unknown;
};

export function nativeUpstream(node: WithStream) {
  const value = (node.streamSettings as Stream | undefined)?.sockopt?.dialerProxy;
  return typeof value === 'string' ? value : undefined;
}

// Keep the wire representation usable by raw exports and by older templates.
export function withNativeUpstream<T extends WithStream>(node: T, tag?: string): T {
  const stream = { ...(node.streamSettings as Stream | undefined) };
  const sockopt = { ...stream.sockopt };
  if (!tag && !Object.hasOwn(sockopt, 'dialerProxy')) return node;
  if (tag) sockopt.dialerProxy = tag;
  else delete sockopt.dialerProxy;
  if (Object.keys(sockopt).length) stream.sockopt = sockopt;
  else delete stream.sockopt;
  const next = { ...node };
  if (Object.keys(stream).length) next.streamSettings = stream;
  else delete next.streamSettings;
  return next;
}

export function outboundRef(tag: string, refs: Record<string, string> = {}) {
  return Object.hasOwn(refs, tag) ? refs[tag] : `out:${tag}`;
}

export function displayOutboundRef(ref: string, refs: Record<string, string> = {}) {
  return ref.startsWith('out:')
    ? ref.slice(4)
    : (Object.keys(refs).find((tag) => refs[tag] === ref) ?? ref);
}
