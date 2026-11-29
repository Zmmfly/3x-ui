import { describe, expect, it } from 'vitest';
import { DEFAULT_SOCKS_TAG_TEMPLATE, prepareSocksBatch } from '@/pages/xray/outbounds/socks-batch';

const batchTime = new Date(2026, 0, 9, 13, 4, 5);
const plain = 'socks5://user%40office:p%3Ass@proxy.example:1080';
const remoteDns = 'SOCKS5H://[2001:db8::1]:1081';
const parse = (links: string, template = DEFAULT_SOCKS_TAG_TEMPLATE, taken: string[] = []) =>
  prepareSocksBatch(links, template, batchTime, new Set(taken));

describe('SOCKS batch import', () => {
  it('shares one local timestamp, ignores blank lines and preserves SOCKS5H and encoded credentials', () => {
    const batch = parse('\r\n' + plain + '\r\n \r\n' + remoteDns);
    expect(batch.errors).toEqual([]);
    expect(batch.outbounds).toEqual([
      {
        tag: '260109-130405-001',
        protocol: 'socks',
        settings: {
          servers: [
            {
              address: 'proxy.example',
              port: 1080,
              users: [{ user: 'user@office', pass: 'p:ss' }],
            },
          ],
        },
      },
      {
        tag: '260109-130405-002',
        protocol: 'socks',
        targetStrategy: 'AsIs',
        settings: { servers: [{ address: '2001:db8::1', port: 1081, users: [] }] },
      },
    ]);
  });

  it('renders custom variables without treating their contents as more variables', () => {
    const { outbounds } = parse(
      'socks5h://%7Bseq%7D:pass@localhost:1080',
      '{scheme}-{host}-{port}-{user}-{seq:4}-{time:hhmmss}',
    );
    expect(outbounds[0].tag).toBe('socks5h-localhost-1080-{seq}-0001-130405');
  });

  it('keeps numbers beyond the minimum width and reports original line numbers', () => {
    const many = Array(1001).fill(plain).join('\n');
    expect(parse(many).outbounds[1000].tag).toBe('260109-130405-1001');
    const result = parse(
      ['', plain, 'http://wrong.example:1080', '', remoteDns].join('\n'),
      '{seq}',
      ['001'],
    );
    expect(result.errors).toEqual([
      { line: 2, reason: 'pages.xray.outboundForm.tagDuplicate' },
      { line: 3, reason: 'pages.xray.outboundForm.socks5LinkInvalid' },
    ]);
    expect(result.outbounds[0].tag).toBe('003');
  });

  it('flags duplicate, empty and reserved generated tags', () => {
    expect(parse(plain + '\n' + plain, '{host}').errors).toEqual([
      { line: 2, reason: 'pages.xray.outboundForm.tagDuplicate' },
    ]);
    expect(parse(remoteDns, '{user}').errors[0].reason).toBe('pages.xray.outboundForm.tagRequired');
    expect(parse(plain, '_bl_{seq}').errors[0].reason).toBe('pages.xray.balancer.reservedPrefix');
  });

  it.each([' ', '{pass}', '{seq:0}', 'x{seq', '{{host}}', '{seq}}'])(
    'rejects the invalid template "%s"',
    (template) => {
      expect(parse(plain, template)).toEqual({ outbounds: [], errors: [], invalidTemplate: true });
    },
  );
});
