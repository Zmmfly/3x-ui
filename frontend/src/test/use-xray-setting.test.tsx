import type { ReactNode } from 'react';
import { act, renderHook, waitFor } from '@testing-library/react';
import { QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useXraySetting } from '@/hooks/useXraySetting';
import { makeTestQueryClient } from '@/test/test-utils';
import { HttpUtil, Msg } from '@/utils';

function xrayPayload(overrides: Record<string, unknown> = {}) {
  return {
    xraySetting: {},
    inboundTags: [],
    clientReverseTags: [],
    outboundTestUrl: 'https://test.example',
    subscriptionOutbounds: [],
    subscriptionOutboundTags: [],
    ...overrides,
  };
}

afterEach(() => {
  vi.restoreAllMocks();
});

beforeEach(() => {
  vi.spyOn(HttpUtil, 'get').mockResolvedValue(new Msg(true, '', []));
});

describe('useXraySetting', () => {
  it('refreshes server-derived outbounds while the editor is dirty', async () => {
    let payload = xrayPayload({ subscriptionOutbounds: [{ tag: 'before' }] });
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url) => {
      if (url === '/panel/api/xray/') return new Msg(true, '', JSON.stringify(payload));
      return new Msg(true, '');
    });
    const queryClient = makeTestQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useXraySetting(), { wrapper });

    await waitFor(() => expect(result.current.fetched).toBe(true));
    act(() => result.current.setXraySetting('{"outbounds":[]}'));
    payload = xrayPayload({ subscriptionOutbounds: [{ tag: 'after' }] });
    await act(async () => result.current.fetchAll());

    await waitFor(() => expect(result.current.subscriptionOutbounds).toEqual([{ tag: 'after' }]));
    expect(result.current.xraySetting).toBe('{"outbounds":[]}');
  });

  // xray-core 26.10.10 runs a Lua dns.script that addresses servers by id; stripped
  // on load, the next template save would silently delete both.
  it('keeps the dns script and server ids through the load', async () => {
    const payload = xrayPayload({
      xraySetting: {
        dns: { script: 'dns.lua', servers: [{ address: '1.1.1.1', port: 53, id: 'cf' }] },
      },
    });
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url) => {
      if (url === '/panel/api/xray/') return new Msg(true, '', JSON.stringify(payload));
      return new Msg(true, '');
    });
    const queryClient = makeTestQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useXraySetting(), { wrapper });

    await waitFor(() => expect(result.current.fetched).toBe(true));
    const loaded = JSON.parse(result.current.xraySetting) as {
      dns: { script?: string; servers: Array<Record<string, unknown>> };
    };
    expect(loaded.dns.script).toBe('dns.lua');
    expect(loaded.dns.servers[0].id).toBe('cf');
  });

  it('stops waiting for a busy probe when the page is closed', async () => {
    let tries = 0;
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url, _data, options) => {
      if (url === '/panel/api/xray/') return new Msg(true, '', JSON.stringify(xrayPayload()));
      if (++tries > 1) {
        const signal = options?.signal;
        if (!signal) throw new Error('missing probe signal');
        await new Promise<void>((resolve) =>
          signal.addEventListener('abort', () => resolve(), { once: true }),
        );
      }
      return new Msg(true, '', [{ success: false, busy: true }]);
    });
    const queryClient = makeTestQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result, unmount } = renderHook(() => useXraySetting(), { wrapper });
    await waitFor(() => expect(result.current.fetched).toBe(true));
    let probe: Promise<unknown>;
    act(() => {
      probe = result.current.testOutbound(0, { tag: 'edge', protocol: 'socks' }, 'http');
    });
    await waitFor(() => expect(tries).toBe(2));
    unmount();
    await expect(probe!).resolves.toBeNull();
    expect(tries).toBe(2);
  });

  it('keeps the outbound test URL input empty when it is cleared', async () => {
    const payload = xrayPayload({ outboundTestUrl: 'https://www.google.com/generate_204' });
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url) => {
      if (url === '/panel/api/xray/') return new Msg(true, '', JSON.stringify(payload));
      return new Msg(true, '');
    });
    const queryClient = makeTestQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useXraySetting(), { wrapper });

    await waitFor(() => expect(result.current.fetched).toBe(true));
    act(() => result.current.setOutboundTestUrl(''));

    expect(result.current.outboundTestUrl).toBe('');
    expect(result.current.saveDisabled).toBe(true);
  });

  it('batches chained TCP-mode nodes in the HTTP queue and retries only untested nodes', async () => {
    const payload = xrayPayload({
      xraySetting: {
        outbounds: [
          { protocol: 'socks', tag: 'plain' },
          { protocol: 'socks', tag: 'managed' },
          {
            protocol: 'socks',
            tag: 'legacy',
            streamSettings: { sockopt: { dialerProxy: 'plain' } },
          },
        ],
        xuiOutboundChains: { 'out:managed': 'out:plain', 'sub:1:node': 'out:plain' },
      },
      subscriptionOutbounds: [
        { protocol: 'socks', tag: 'sub-chain' },
        { protocol: 'mihomo', tag: 'clash' },
      ],
      subscriptionOutboundRefs: { 'sub-chain': 'sub:1:node' },
    });
    const batches: string[][] = [];
    const tcp: string[] = [];
    let active = 0;
    let peak = 0;
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url, data) => {
      if (url === '/panel/api/xray/') return new Msg(true, '', JSON.stringify(payload));
      const body = data as { outbounds: string; mode: string; useRuntime?: boolean };
      const tags = (JSON.parse(body.outbounds) as { tag: string }[]).map((o) => o.tag);
      if (body.mode === 'tcp') {
        tcp.push(...tags);
        return new Msg(
          true,
          '',
          tags.map((tag) => ({ tag, success: true, mode: 'tcp' })),
        );
      }
      expect(body.useRuntime).toBe(true);
      batches.push(tags);
      const first = batches.length === 1;
      peak = Math.max(peak, ++active);
      await Promise.resolve();
      --active;
      return new Msg(
        true,
        '',
        tags.map((tag) => {
          if (first && tag === 'managed') return { tag, success: false, busy: true };
          if (tag === 'legacy')
            return { tag, success: false, error: 'connection refused', mode: 'http' };
          return { tag, success: true, delay: 9, mode: 'http' };
        }),
      );
    });
    const queryClient = makeTestQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useXraySetting(), { wrapper });
    await waitFor(() => expect(result.current.fetched).toBe(true));
    await act(async () => {
      await Promise.all([
        result.current.testAllOutbounds('tcp'),
        result.current.testAllOutbounds('tcp'),
      ]);
    });
    expect(tcp).toEqual(['plain']);
    expect(batches).toEqual([['managed', 'legacy'], ['managed'], ['sub-chain', 'clash']]);
    expect(peak).toBe(1);
    expect(result.current.outboundTestStates[1].result).toMatchObject({ success: true, delay: 9 });
    expect(result.current.outboundTestStates[2].result?.error).toBe('connection refused');
    expect(result.current.subscriptionTestStates['sub-chain'].result?.success).toBe(true);
  });

  // The core lowercases a protocol id and a transport name before resolving
  // either, so a differently spelled UDP outbound must still skip the TCP dial.
  it.each<[string, Record<string, unknown>, string]>([
    ['probes a canonical UDP outbound over HTTP', { protocol: 'wireguard', tag: 'wg' }, 'http'],
    [
      'probes a "WireGuard"-spelled outbound over HTTP',
      { protocol: 'WireGuard', tag: 'wg' },
      'http',
    ],
    ['probes a "HyStErIa"-spelled outbound over HTTP', { protocol: 'HyStErIa', tag: 'hy' }, 'http'],
    [
      'probes a "KCP" transport over HTTP',
      { protocol: 'vless', tag: 'kcp', streamSettings: { network: 'KCP' } },
      'http',
    ],
    [
      'probes an "mkcp" transport over HTTP',
      { protocol: 'vless', tag: 'mkcp', streamSettings: { network: 'mkcp' } },
      'http',
    ],
    ['probes a plain vless outbound over TCP', { protocol: 'vless', tag: 'plain' }, 'tcp'],
    ['probes default MASQUE over HTTP', { protocol: 'masque', tag: 'quic' }, 'http'],
    [
      'keeps h2-only MASQUE on TCP',
      { protocol: 'masque', tag: 'h2', streamSettings: { tlsSettings: { alpn: ['h2'] } } },
      'tcp',
    ],
  ])('%s', async (_name, outbound, want) => {
    const bodies: Array<Record<string, unknown>> = [];
    vi.spyOn(HttpUtil, 'post').mockImplementation(async (url, data) => {
      if (url === '/panel/api/xray/') {
        return new Msg(true, '', JSON.stringify(xrayPayload()));
      }
      bodies.push(data as Record<string, unknown>);
      return new Msg(true, '', [{ success: true, mode: 'http' }]);
    });
    const queryClient = makeTestQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useXraySetting(), { wrapper });

    await waitFor(() => expect(result.current.fetched).toBe(true));
    await act(async () => {
      await result.current.testOutbound(0, outbound, 'tcp');
    });

    expect(bodies).toHaveLength(1);
    expect(bodies[0].mode).toBe(want);
  });
});
