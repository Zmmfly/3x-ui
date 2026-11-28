export function formatOutboundTag(tag: string, poolName?: string): string {
  return poolName ? `${poolName} (${tag})` : tag;
}
