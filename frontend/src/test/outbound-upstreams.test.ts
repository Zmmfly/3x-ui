import { describe, expect, it } from 'vitest';

import type { XraySettingsValue } from '@/hooks/useXraySetting';
import { propagateOutboundTagRename } from '@/pages/xray/basics/helpers';
import {
  editableOutbound,
  setUpstream,
  manualUpstream,
  setManualUpstream,
} from '@/pages/xray/outbounds/outbound-chains';
import { applyOutboundDeletion } from '@/pages/xray/reference-cleanup';
import { rawOutboundToFormValues, formValuesToWirePayload } from '@/lib/xray/outbound-form-adapter';

describe('outbound upstream assignments', () => {
  it('keeps the logical subscription target through a rename and a reused display tag', () => {
    const template: XraySettingsValue = {};
    const leaf = { tag: 'leaf', streamSettings: { sockopt: { dialerProxy: 'source-a' } } };
    const refs = { 'source-a': 'sub:2:original' };
    expect(manualUpstream(leaf, template, refs)).toBe('sub:2:original');
    setManualUpstream(template, leaf, 'sub:2:original', refs);
    const updated = { 'source-b': 'sub:2:original', 'source-a': 'sub:2:other' };
    expect(editableOutbound(leaf, template, updated)).toMatchObject({
      streamSettings: { sockopt: { dialerProxy: 'source-b' } },
    });
    expect(leaf.streamSettings.sockopt.dialerProxy).toBe('source-a');
    const missing = { 'source-a': 'sub:2:other' };
    setManualUpstream(template, leaf, manualUpstream(leaf, template, missing), missing);
    expect(template.xuiOutboundChains).toEqual({ 'out:leaf': 'sub:2:original' });
  });

  it('clears both the saved parent and the native dialer while retaining other socket options', () => {
    const template: XraySettingsValue = { xuiOutboundChains: { 'out:child': 'out:previous' } };
    const child = {
      tag: 'child',
      protocol: 'socks',
      streamSettings: { network: 'ws', sockopt: { mark: 7, dialerProxy: 'previous' } },
    };
    const direct = setManualUpstream(template, child);
    expect(direct).toEqual({ ...child, streamSettings: { network: 'ws', sockopt: { mark: 7 } } });
    expect(template.xuiOutboundChains).toBeUndefined();
    expect(manualUpstream(direct, template)).toBeUndefined();
    expect(child.streamSettings.sockopt.dialerProxy).toBe('previous');
  });

  it('keeps the selected logical parent when Sockopts is disabled and the subscription tag changes', () => {
    const raw = {
      tag: 'child',
      protocol: 'socks',
      streamSettings: { sockopt: { dialerProxy: 'old', mark: 7 } },
    };
    const form = rawOutboundToFormValues(raw, { old: 'sub:1:node' });
    expect(form.upstreamRef).toBe('sub:1:node');
    expect(form.streamSettings?.sockopt).toEqual({ mark: 7 });
    delete form.streamSettings;
    const saved = formValuesToWirePayload(form, { renamed: 'sub:1:node' });
    expect(saved.streamSettings).toEqual({ sockopt: { dialerProxy: 'renamed' } });
    expect(saved).not.toHaveProperty('upstreamRef');
    delete form.upstreamRef;
    expect(formValuesToWirePayload(form)).not.toHaveProperty('streamSettings');
    expect(raw.streamSettings.sockopt).toEqual({ dialerProxy: 'old', mark: 7 });
  });

  it('retains a dependent assignment when its upstream is deleted and clears it on explicit request', () => {
    const template: XraySettingsValue = { outbounds: [{ tag: 'proxy' }, { tag: 'leaf' }] };
    setUpstream(template, 'out:leaf', 'out:proxy');
    setUpstream(template, 'out:proxy', 'out:direct');
    propagateOutboundTagRename(template, 'proxy', 'renamed');
    expect(template.xuiOutboundChains).toEqual({
      'out:leaf': 'out:renamed',
      'out:renamed': 'out:direct',
    });
    template.outbounds![0]!.tag = 'renamed';
    applyOutboundDeletion(template, 0);
    expect(template.xuiOutboundChains).toEqual({ 'out:leaf': 'out:renamed' });
    setUpstream(template, 'out:leaf');
    expect(template.xuiOutboundChains).toBeUndefined();
  });
});
