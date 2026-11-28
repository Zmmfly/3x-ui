import { z } from 'zod';

import { OutboundPoolPolicySchema, OutboundPoolSchema } from '@/generated/zod';

export { EgressPoolStateSchema as PoolStateSchema } from '@/generated/zod';
export type {
  OutboundPool,
  EgressPoolState as PoolState,
  OutboundPoolPolicy as PoolPolicy,
} from '@/generated/zod';

const nameError = 'pages.xray.outboundPools.nameError';
const intervalError = 'pages.xray.outboundPools.intervalError';

export const PoolFormSchema = OutboundPoolSchema.pick({ name: true, members: true }).extend({
  name: z
    .string()
    .trim()
    .min(1, nameError)
    .refine((name) => new TextEncoder().encode(name).length <= 256, nameError),
  members: z.array(z.string()).min(1, 'pages.xray.balancerSelectorRequired'),
});

export const PoolPolicySchema = OutboundPoolPolicySchema.extend({
  probeInterval: z
    .number({ error: intervalError })
    .int(intervalError)
    .min(5, intervalError)
    .max(9_223_372_036, intervalError),
});

export type PoolFormValues = z.infer<typeof PoolFormSchema>;
