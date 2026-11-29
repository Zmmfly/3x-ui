import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { z } from 'zod';

import { HttpUtil, Msg } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { keys } from '@/api/queryKeys';
import { editableOutbound, manualUpstream } from '@/pages/xray/outbounds/outbound-chains';
import { isOutboundProtocol } from '@/schemas/primitives';
import {
  OutboundTrafficListSchema,
  OutboundTestResultListSchema,
  XrayConfigPayloadSchema,
  XraySettingsValueSchema,
  type OutboundTestResult,
  type OutboundTrafficRow,
} from '@/schemas/xray';

const DEFAULT_TEST_URL = 'https://www.google.com/generate_204';
// One HTTP-mode batch request tests this many outbounds through a single
// shared temp xray instance; chunking keeps responses bounded (~30s worst
// case — each probe is a cold plus a warm request) and lands Test All
// results progressively.
const HTTP_BATCH_CHUNK = 16;

function normalizeOutboundTestUrl(url: string) {
  return url || DEFAULT_TEST_URL;
}

// The core lowercases a protocol id and a transport name before resolving
// either, so "WireGuard"/"KCP" still build a UDP handler a TCP dial misreports.
export function isUdpOutbound(outbound: unknown): boolean {
  const o = outbound as
    | {
        protocol?: unknown;
        streamSettings?: { network?: unknown; tlsSettings?: { alpn?: unknown } };
      }
    | null
    | undefined;
  const rawNetwork = o?.streamSettings?.network;
  const network = typeof rawNetwork === 'string' ? rawNetwork.toLowerCase() : '';
  if (isOutboundProtocol(o, 'masque')) {
    const alpn = o?.streamSettings?.tlsSettings?.alpn;
    return !Array.isArray(alpn) || !alpn.includes('h2') || alpn.includes('h3');
  }
  return (
    isOutboundProtocol(o, 'wireguard') ||
    isOutboundProtocol(o, 'hysteria') ||
    isOutboundProtocol(o, 'amneziawg') ||
    network === 'hysteria' ||
    network === 'kcp' ||
    // The core resolves "kcp" and "mkcp" to the same mKCP transport.
    network === 'mkcp' ||
    network === 'quic'
  );
}

function probeUpstream(
  outbound: unknown,
  template: XraySettingsValue | null,
  refs?: Record<string, string>,
) {
  return outbound && typeof outbound === 'object'
    ? manualUpstream(outbound as { tag?: string; streamSettings?: unknown }, template, refs)
    : undefined;
}

// A raw dial bypasses the upstream chain, and only reaches the local bridge of a native Clash node.
export function requiresHttpProbe(
  outbound: unknown,
  template: XraySettingsValue | null = null,
  refs?: Record<string, string>,
): boolean {
  return (
    !!probeUpstream(outbound, template, refs) ||
    (outbound as { protocol?: unknown } | null)?.protocol === 'mihomo' ||
    isUdpOutbound(outbound)
  );
}

export type OutboundTestMode = 'tcp' | 'http' | 'real';

export function effectiveTestMode<T extends string>(
  outbound: unknown,
  mode: T,
  template: XraySettingsValue | null = null,
  refs?: Record<string, string>,
): T | 'http' {
  return mode === 'tcp' && requiresHttpProbe(outbound, template, refs) ? 'http' : mode;
}

export type { OutboundTrafficRow, OutboundTestResult };

export type XraySettingsValue = z.infer<typeof XraySettingsValueSchema>;

export interface OutboundTestState {
  testing?: boolean;
  result?: OutboundTestResult | null;
  checkedAt?: number;
  mode?: string;
}

export type SetTemplate = (
  next: XraySettingsValue | null | ((prev: XraySettingsValue | null) => XraySettingsValue | null),
) => void;

export interface UseXraySettingResult {
  fetched: boolean;
  spinning: boolean;
  saveDisabled: boolean;
  fetchError: string;
  xraySetting: string;
  setXraySetting: (next: string) => void;
  templateSettings: XraySettingsValue | null;
  setTemplateSettings: SetTemplate;
  outboundTestUrl: string;
  setOutboundTestUrl: (v: string) => void;
  inboundTags: string[];
  clientReverseTags: string[];
  subscriptionOutbounds: unknown[];
  subscriptionOutboundTags: string[];
  outboundPools: NonNullable<XrayConfigPayload['outboundPools']>;
  subscriptionOutboundRefs?: Record<string, string>;
  outboundsTraffic: OutboundTrafficRow[];
  outboundTestStates: Record<number, OutboundTestState>;
  subscriptionTestStates: Record<string, OutboundTestState>;
  testingAll: boolean;
  fetchAll: () => Promise<void>;
  fetchOutboundsTraffic: () => Promise<void>;
  resetOutboundsTraffic: (tag: string) => Promise<void>;
  testOutbound: (
    index: number,
    outbound: unknown,
    mode?: string,
  ) => Promise<OutboundTestResult | null>;
  testSubscriptionOutbound: (
    tag: string,
    outbound: unknown,
    mode?: string,
  ) => Promise<OutboundTestResult | null>;
  testAllOutbounds: (mode?: string) => Promise<void>;
  saveAll: () => Promise<void>;
  resetToDefault: () => Promise<void>;
}

type XrayConfigPayload = z.infer<typeof XrayConfigPayloadSchema>;

export async function fetchXrayConfig(): Promise<XrayConfigPayload> {
  const msg = await HttpUtil.post('/panel/api/xray/', undefined, { silent: true });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to load xray config');
  if (typeof msg.obj !== 'string')
    throw new Error('Malformed xray config response: expected string');
  let parsed: unknown;
  try {
    parsed = JSON.parse(msg.obj);
  } catch (e) {
    const err = e as Error;
    throw new Error(`Malformed xray config response: ${err.message}`, { cause: e });
  }
  const result = XrayConfigPayloadSchema.safeParse(parsed);
  if (!result.success) {
    console.warn('[zod] xray/ config payload failed validation', result.error.issues);
    return parsed as XrayConfigPayload;
  }
  return result.data;
}

async function fetchOutboundsTraffic(): Promise<OutboundTrafficRow[]> {
  const msg = await HttpUtil.get('/panel/api/xray/getOutboundsTraffic', undefined, {
    silent: true,
  });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to fetch outbounds traffic');
  const validated = parseMsg(msg, OutboundTrafficListSchema, 'xray/getOutboundsTraffic');
  return Array.isArray(validated.obj) ? validated.obj : [];
}

export function useXraySetting(): UseXraySettingResult {
  const queryClient = useQueryClient();

  const configQuery = useQuery({
    queryKey: keys.xray.config(),
    queryFn: fetchXrayConfig,
    staleTime: Infinity,
  });

  const trafficQuery = useQuery({
    queryKey: keys.xray.outboundsTraffic(),
    queryFn: fetchOutboundsTraffic,
    staleTime: Infinity,
  });

  const [xraySetting, setXraySettingState] = useState('');
  const [templateSettings, setTemplateSettingsState] = useState<XraySettingsValue | null>(null);
  const [outboundTestUrl, setOutboundTestUrlState] = useState(DEFAULT_TEST_URL);
  const [savedXraySetting, setSavedXraySetting] = useState('');
  const [savedOutboundTestUrl, setSavedOutboundTestUrl] = useState(DEFAULT_TEST_URL);
  const config = configQuery.data;
  const inboundTags = useMemo(() => config?.inboundTags || [], [config]);
  const clientReverseTags = useMemo(() => config?.clientReverseTags || [], [config]);
  const subscriptionOutbounds = useMemo<unknown[]>(
    () => config?.subscriptionOutbounds || [],
    [config],
  );
  const subscriptionOutboundRefs = config?.subscriptionOutboundRefs;
  const subscriptionOutboundTags = useMemo(() => config?.subscriptionOutboundTags || [], [config]);
  const outboundPools = useMemo(() => config?.outboundPools ?? [], [config]);
  const [outboundTestStates, setOutboundTestStates] = useState<Record<number, OutboundTestState>>(
    {},
  );
  // Subscription outbounds aren't in templateSettings.outbounds, so their test
  // results are keyed by tag rather than by index.
  const [subscriptionTestStates, setSubscriptionTestStates] = useState<
    Record<string, OutboundTestState>
  >({});
  const [testingAll, setTestingAll] = useState(false);
  const allProbesRunning = useRef(false);
  const probeRequests = useRef<AbortController | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    probeRequests.current = controller;
    return () => controller.abort();
  }, []);

  const syncingRef = useRef(false);
  const xraySettingRef = useRef('');
  const outboundTestUrlRef = useRef(outboundTestUrl);
  const savedXraySettingRef = useRef(savedXraySetting);
  const savedOutboundTestUrlRef = useRef(savedOutboundTestUrl);
  const templateSettingsRef = useRef<XraySettingsValue | null>(null);
  const subscriptionOutboundsRef = useRef<unknown[]>([]);

  const [syncedConfig, setSyncedConfig] = useState<XrayConfigPayload | undefined>();

  useEffect(() => {
    xraySettingRef.current = xraySetting;
    outboundTestUrlRef.current = outboundTestUrl;
    savedXraySettingRef.current = savedXraySetting;
    savedOutboundTestUrlRef.current = savedOutboundTestUrl;
    templateSettingsRef.current = templateSettings;
    subscriptionOutboundsRef.current = subscriptionOutbounds;
  });

  // Adopt a fetched config during render, so the editor never paints one frame
  // of the previous config after a refetch. Local edits win over the refetch.
  if (config && config !== syncedConfig) {
    setSyncedConfig(config);
    const isDirty =
      savedXraySetting !== xraySetting ||
      savedOutboundTestUrl !== normalizeOutboundTestUrl(outboundTestUrl);
    if (!isDirty) {
      const pretty = JSON.stringify(config.xraySetting, null, 2);
      const nextUrl = normalizeOutboundTestUrl(config.outboundTestUrl || '');
      setXraySettingState(pretty);
      setTemplateSettingsState(config.xraySetting);
      setSavedXraySetting(pretty);
      setOutboundTestUrlState(nextUrl);
      setSavedOutboundTestUrl(nextUrl);
    }
  }

  const fetched = configQuery.data !== undefined || configQuery.isError;
  const fetchError = configQuery.error ? (configQuery.error as Error).message : '';

  const setXraySetting = useCallback((next: string) => {
    setXraySettingState(next);
    if (syncingRef.current) return;
    try {
      const parsed = JSON.parse(next);
      syncingRef.current = true;
      setTemplateSettingsState(parsed);
      syncingRef.current = false;
    } catch {
      /* ignore — wait for user to finish */
    }
  }, []);

  const setTemplateSettings: SetTemplate = useCallback((nextOrFn) => {
    setTemplateSettingsState((prev) => {
      const next = typeof nextOrFn === 'function' ? nextOrFn(prev) : nextOrFn;
      if (next == null) return next;
      if (!syncingRef.current) {
        try {
          syncingRef.current = true;
          setXraySettingState(JSON.stringify(next, null, 2));
        } finally {
          syncingRef.current = false;
        }
      }
      return next;
    });
  }, []);

  const setOutboundTestUrl = useCallback((v: string) => {
    setOutboundTestUrlState(v);
  }, []);

  const fetchAll = useCallback(async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: keys.xray.config() }),
      queryClient.invalidateQueries({ queryKey: keys.xray.outboundPools() }),
    ]);
  }, [queryClient]);

  const fetchOutboundsTrafficCb = useCallback(async () => {
    await queryClient.invalidateQueries({ queryKey: keys.xray.outboundsTraffic() });
  }, [queryClient]);

  const saveMut = useMutation({
    mutationFn: async () => {
      const sentXraySetting = xraySettingRef.current;
      const sentTestUrl = normalizeOutboundTestUrl(outboundTestUrlRef.current);
      const msg = await HttpUtil.post('/panel/api/xray/update', {
        xraySetting: sentXraySetting,
        outboundTestUrl: sentTestUrl,
      });
      return { msg, sentXraySetting, sentTestUrl };
    },
    onSuccess: ({ msg, sentXraySetting, sentTestUrl }) => {
      if (!msg?.success) return;
      setSavedXraySetting(sentXraySetting);
      setSavedOutboundTestUrl(sentTestUrl);
      queryClient.invalidateQueries({ queryKey: keys.xray.config() });
    },
  });

  const resetTrafficMut = useMutation({
    mutationFn: (tag: string) => HttpUtil.post('/panel/api/xray/resetOutboundsTraffic', { tag }),
    onSuccess: (msg) => {
      if (msg?.success) queryClient.invalidateQueries({ queryKey: keys.xray.outboundsTraffic() });
    },
  });

  const resetDefaultMut = useMutation({
    mutationFn: async (): Promise<Msg<XraySettingsValue>> => {
      const raw = await HttpUtil.get('/panel/api/setting/getDefaultJsonConfig');
      return parseMsg(raw, XraySettingsValueSchema, 'setting/getDefaultJsonConfig');
    },
    onSuccess: (msg) => {
      if (msg?.success && msg.obj) {
        const cloned = JSON.parse(JSON.stringify(msg.obj));
        setTemplateSettings(cloned);
      }
    },
  });

  const saveAll = useCallback(async () => {
    await saveMut.mutateAsync();
  }, [saveMut]);
  const resetOutboundsTraffic = useCallback(
    async (tag: string) => {
      await resetTrafficMut.mutateAsync(tag);
    },
    [resetTrafficMut],
  );
  const resetToDefault = useCallback(async () => {
    await resetDefaultMut.mutateAsync();
  }, [resetDefaultMut]);

  const spinning = saveMut.isPending || resetDefaultMut.isPending;

  const probeModeFor = useCallback(
    (outbound: unknown, mode: string) =>
      effectiveTestMode(outbound, mode, templateSettingsRef.current, subscriptionOutboundRefs),
    [subscriptionOutboundRefs],
  );

  // Shared POST + parse for a batch of outbound tests. The backend probes the
  // whole batch through one shared temp xray instance and returns results in
  // request order; this aligns them by index and shapes failures so every
  // input gets an OutboundTestResult.
  const postOutboundTestBatch = useCallback(
    async (outbounds: unknown[], effMode: string): Promise<OutboundTestResult[]> => {
      const tags = outbounds.map((node) => (node as { tag?: string } | null)?.tag);
      const failure = (index: number, error: string): OutboundTestResult => ({
        tag: tags[index],
        success: false,
        error,
        mode: effMode,
      });
      const results = tags.map((_, index) => failure(index, 'Missing result'));
      let pending = tags.map((_, index) => index);
      try {
        const template = templateSettingsRef.current;
        const needsChain = outbounds.some((node) =>
          probeUpstream(node, template, subscriptionOutboundRefs),
        );
        const useRuntime = needsChain && savedXraySettingRef.current === xraySettingRef.current;
        const project = (node: unknown) =>
          node && typeof node === 'object'
            ? editableOutbound(node as Record<string, unknown>, template, subscriptionOutboundRefs)
            : node;
        const context = [...(template?.outbounds ?? []), ...subscriptionOutboundsRef.current];
        const body = useRuntime
          ? { useRuntime: true }
          : { allOutbounds: JSON.stringify(context.map(project)) };
        const nodes = outbounds.map(project);
        const signal = probeRequests.current?.signal;
        while (pending.length) {
          signal?.throwIfAborted();
          const raw = await HttpUtil.post(
            '/panel/api/xray/testOutbounds',
            {
              ...body,
              outbounds: JSON.stringify(pending.map((i) => nodes[i])),
              mode: effMode,
            },
            { signal, silent: true },
          );
          const msg = parseMsg(raw, OutboundTestResultListSchema, 'xray/testOutbounds');
          if (!msg?.success || !Array.isArray(msg.obj))
            throw new Error(msg?.msg || 'Unknown error');
          const list = msg.obj;
          // The server already waited for the probe runner. Retry only items that never ran.
          pending = pending.filter((index, offset) => {
            const result = list[offset];
            if (result?.busy) return true;
            if (result) results[index] = { tag: tags[index], ...result };
            return false;
          });
        }
      } catch (err) {
        for (const i of pending)
          results[i] = failure(i, err instanceof Error ? err.message : String(err));
      }
      return results;
    },
    [subscriptionOutboundRefs],
  );

  const testOutbound = useCallback(
    async (index: number, outbound: unknown, mode = 'tcp'): Promise<OutboundTestResult | null> => {
      if (!outbound) return null;
      const effMode = probeModeFor(outbound, mode);
      setOutboundTestStates((prev) => ({
        ...prev,
        [index]: { testing: true, result: null, mode: effMode },
      }));
      const [result] = await postOutboundTestBatch([outbound], effMode);
      const checkedAt = Date.now();
      setOutboundTestStates((prev) => ({
        ...prev,
        [index]: { testing: false, result, checkedAt },
      }));
      return result.success ? result : null;
    },
    [postOutboundTestBatch, probeModeFor],
  );

  // Test a subscription outbound (not present in templateSettings.outbounds);
  // results are keyed by tag in subscriptionTestStates.
  const testSubscriptionOutbound = useCallback(
    async (tag: string, outbound: unknown, mode = 'tcp'): Promise<OutboundTestResult | null> => {
      if (!outbound || !tag) return null;
      const effMode = probeModeFor(outbound, mode);
      setSubscriptionTestStates((prev) => ({
        ...prev,
        [tag]: { ...prev[tag], testing: true, mode: effMode },
      }));
      const [result] = await postOutboundTestBatch([outbound], effMode);
      const checkedAt = Date.now();
      setSubscriptionTestStates((prev) => ({
        ...prev,
        [tag]: { testing: false, result, checkedAt },
      }));
      return result.success ? result : null;
    },
    [postOutboundTestBatch, probeModeFor],
  );

  const testAllOutbounds = useCallback(
    async (mode = 'tcp') => {
      // Template outbounds key their results by index (outboundTestStates);
      // subscription outbounds aren't in the template, so they key by tag
      // (subscriptionTestStates). Both go through the same probe endpoint.
      const templateList = templateSettingsRef.current?.outbounds || [];
      const subList = (subscriptionOutboundsRef.current || []) as Array<{
        tag?: string;
        protocol?: string;
      }>;
      if ((templateList.length === 0 && subList.length === 0) || allProbesRunning.current) return;
      allProbesRunning.current = true;
      setTestingAll(true);
      const signal = probeRequests.current?.signal;
      try {
        type TcpEntry =
          | { kind: 'tpl'; index: number; outbound: unknown }
          | { kind: 'sub'; tag: string; outbound: unknown };
        const tcpQueue: TcpEntry[] = [];
        // HTTP batches stay homogeneous (all template or all subscription) so a
        // tag shared between a template and a subscription outbound can't collide
        // inside one batch, and each batch's results route to one state map.
        const probeMode = mode === 'real' ? 'real' : 'http';
        const httpTplQueue: { index: number; outbound: unknown }[] = [];
        const httpSubQueue: { tag: string; outbound: unknown }[] = [];
        const enqueue = (
          ob: { tag?: string; protocol?: string },
          kind: 'tpl' | 'sub',
          index: number,
          tag: string,
        ) => {
          if (
            isOutboundProtocol(ob, 'blackhole') ||
            isOutboundProtocol(ob, 'loopback') ||
            ob?.tag === 'blocked'
          ) {
            return;
          }
          // freedom ("direct") and dns aren't proxies — skip them in every mode.
          if (isOutboundProtocol(ob, 'freedom') || isOutboundProtocol(ob, 'dns')) return;
          if (kind === 'sub' && !tag) return;
          const toHttp = probeModeFor(ob, mode) !== 'tcp';
          if (kind === 'tpl') {
            if (toHttp) httpTplQueue.push({ index, outbound: ob });
            else tcpQueue.push({ kind: 'tpl', index, outbound: ob });
          } else if (toHttp) {
            httpSubQueue.push({ tag, outbound: ob });
          } else {
            tcpQueue.push({ kind: 'sub', tag, outbound: ob });
          }
        };
        templateList.forEach((ob, i) => enqueue(ob, 'tpl', i, ''));
        subList.forEach((ob) => enqueue(ob, 'sub', -1, typeof ob?.tag === 'string' ? ob.tag : ''));

        // TCP probes are dial-only and cheap server-side; per-item requests
        // keep results landing one by one, each routed to its own state map.
        const runTcpLane = async () => {
          const queue = [...tcpQueue];
          const worker = async () => {
            while (queue.length > 0 && !signal?.aborted) {
              const item = queue.shift();
              if (!item) break;
              if (item.kind === 'sub')
                await testSubscriptionOutbound(item.tag, item.outbound, mode);
              else await testOutbound(item.index, item.outbound, mode);
            }
          };
          await Promise.all(Array.from({ length: Math.min(8, queue.length) }, () => worker()));
        };
        // HTTP probes go out as chunked batches — one temp xray spawn per
        // chunk instead of one per outbound, with results landing per chunk.
        const runTplHttpLane = async () => {
          for (let at = 0; at < httpTplQueue.length && !signal?.aborted; at += HTTP_BATCH_CHUNK) {
            const chunk = httpTplQueue.slice(at, at + HTTP_BATCH_CHUNK);
            setOutboundTestStates((prev) => {
              const next = { ...prev };
              for (const item of chunk)
                next[item.index] = { testing: true, result: null, mode: probeMode };
              return next;
            });
            const results = await postOutboundTestBatch(
              chunk.map((c) => c.outbound),
              probeMode,
            );
            const checkedAt = Date.now();
            setOutboundTestStates((prev) => {
              const next = { ...prev };
              chunk.forEach((item, i) => {
                next[item.index] = { testing: false, result: results[i], checkedAt };
              });
              return next;
            });
          }
        };
        const runSubHttpLane = async () => {
          for (let at = 0; at < httpSubQueue.length && !signal?.aborted; at += HTTP_BATCH_CHUNK) {
            const chunk = httpSubQueue.slice(at, at + HTTP_BATCH_CHUNK);
            setSubscriptionTestStates((prev) => {
              const next = { ...prev };
              for (const item of chunk)
                next[item.tag] = { ...prev[item.tag], testing: true, mode: probeMode };
              return next;
            });
            const results = await postOutboundTestBatch(
              chunk.map((c) => c.outbound),
              probeMode,
            );
            const checkedAt = Date.now();
            setSubscriptionTestStates((prev) => {
              const next = { ...prev };
              chunk.forEach((item, i) => {
                next[item.tag] = { testing: false, result: results[i], checkedAt };
              });
              return next;
            });
          }
        };
        // Both HTTP queues share one runner. Dial-only requests can proceed alongside them.
        const runHttpLane = async () => {
          await runTplHttpLane();
          await runSubHttpLane();
        };
        await Promise.all([runTcpLane(), runHttpLane()]);
      } finally {
        allProbesRunning.current = false;
        setTestingAll(false);
      }
    },
    [testOutbound, testSubscriptionOutbound, postOutboundTestBatch, probeModeFor],
  );

  const saveDisabled =
    savedXraySetting === xraySetting &&
    savedOutboundTestUrl === normalizeOutboundTestUrl(outboundTestUrl);

  const outboundsTraffic = useMemo(() => trafficQuery.data ?? [], [trafficQuery.data]);

  return useMemo(
    () => ({
      fetched,
      spinning,
      saveDisabled,
      fetchError,
      xraySetting,
      setXraySetting,
      templateSettings,
      setTemplateSettings,
      outboundTestUrl,
      setOutboundTestUrl,
      inboundTags,
      clientReverseTags,
      subscriptionOutbounds,
      subscriptionOutboundTags,
      outboundPools,
      subscriptionOutboundRefs,
      outboundsTraffic,
      outboundTestStates,
      subscriptionTestStates,
      testingAll,
      fetchAll,
      fetchOutboundsTraffic: fetchOutboundsTrafficCb,
      resetOutboundsTraffic,
      testOutbound,
      testSubscriptionOutbound,
      testAllOutbounds,
      saveAll,
      resetToDefault,
    }),
    [
      fetched,
      spinning,
      saveDisabled,
      fetchError,
      xraySetting,
      setXraySetting,
      templateSettings,
      setTemplateSettings,
      outboundTestUrl,
      setOutboundTestUrl,
      inboundTags,
      clientReverseTags,
      subscriptionOutbounds,
      subscriptionOutboundTags,
      outboundPools,
      subscriptionOutboundRefs,
      outboundsTraffic,
      outboundTestStates,
      subscriptionTestStates,
      testingAll,
      fetchAll,
      fetchOutboundsTrafficCb,
      resetOutboundsTraffic,
      testOutbound,
      testSubscriptionOutbound,
      testAllOutbounds,
      saveAll,
      resetToDefault,
    ],
  );
}
