import { z } from 'zod';

import { TrojanClientSchema } from './trojan';

// The panel stores the same email/password client fields as Trojan. The core's
// accounts array is generated from the attached clients when the panel applies it.
export const Socks5InboundSettingsSchema = z.object({
  clients: z.array(TrojanClientSchema).default([]),
  udp: z.boolean().default(false),
  ip: z.string().optional(),
});
export type Socks5InboundSettings = z.infer<typeof Socks5InboundSettingsSchema>;
