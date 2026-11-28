import { describe, expect, it } from 'vitest';

import type { XraySettingsValue } from '@/hooks/useXraySetting';
import { propagateOutboundTagRename } from '@/pages/xray/basics/helpers';
import {
  editableOutbound,
  setUpstream,
  storeManualUpstream,
} from '@/pages/xray/outbounds/outbound-chains';
import { applyOutboundDeletion } from '@/pages/xray/reference-cleanup';

describe('outbound upstream assignments', () => {
  it('keeps the logical subscription target through a rename and a reused display tag', () => {
    const template: XraySettingsValue = {};
    const leaf = { tag: 'leaf', streamSettings: { sockopt: { dialerProxy: 'source-a' } } };
    storeManualUpstream(template, leaf, { 'source-a': 'sub:2:original' });
    const updated = { 'source-b': 'sub:2:original', 'source-a': 'sub:2:other' };
    expect(editableOutbound(leaf, template, updated)).toMatchObject({
      streamSettings: { sockopt: { dialerProxy: 'source-b' } },
    });
    expect(leaf.streamSettings.sockopt.dialerProxy).toBe('source-a');
    const missing = { 'source-a': 'sub:2:other' };
    storeManualUpstream(template, editableOutbound(leaf, template, missing), missing);
    expect(template.xuiOutboundChains).toEqual({ 'out:leaf': 'sub:2:original' });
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
