import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { keys } from '@/api/queryKeys';
import { PoolStateSchema, type PoolFormValues, type PoolPolicy } from '@/schemas/outboundPool';
import { HttpUtil } from '@/utils';

const path = '/panel/api/xray/outbound-pools';
const json = { headers: { 'Content-Type': 'application/json' } };

export function useOutboundPoolState() {
  return useQuery({
    queryKey: keys.xray.outboundPools(),
    queryFn: async () => {
      const msg = await HttpUtil.get(path, undefined, { silent: true });
      if (!msg.success) throw new Error(msg.msg);
      return PoolStateSchema.parse(msg.obj);
    },
    refetchInterval: ({ state: { data } }) =>
      data && (data.policy.autoRegion || data.pools.length)
        ? Math.min(60, data.policy.probeInterval) * 1000
        : false,
  });
}

export function useOutboundPools() {
  const client = useQueryClient();
  const query = useOutboundPoolState();
  type Change =
    | { action: 'save'; id?: number; values: PoolFormValues }
    | { action: 'policy'; values: PoolPolicy }
    | { action: 'delete'; id: number };

  const mutation = useMutation({
    mutationFn: (change: Change) => {
      if (change.action === 'delete') return HttpUtil.delete(path + '/' + change.id);
      if (change.action === 'policy') return HttpUtil.post(path + '/policy', change.values, json);
      return HttpUtil.post(change.id == null ? path : path + '/' + change.id, change.values, json);
    },
    onSuccess: async (msg) => {
      if (msg.success) {
        await Promise.all([
          client.invalidateQueries({ queryKey: keys.xray.outboundPools() }),
          client.invalidateQueries({ queryKey: keys.xray.config() }),
        ]);
      }
    },
  });

  return { query, mutation };
}
