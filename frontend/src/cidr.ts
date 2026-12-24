// IPv4 CIDR helpers for checking subnets in the browser. The API checks the same again.

export type Range = { start: number; end: number; bits: number };

// parseCidr reads "a.b.c.d/n" as the range it covers (masked, like the API), or undefined if it is not one.
export function parseCidr(text: string): Range | undefined {
  // No leading zeros, as the API's parser refuses them.
  const octet = "(0|[1-9]\\d{0,2})";
  const match = new RegExp(`^${octet}\\.${octet}\\.${octet}\\.${octet}\\/(\\d{1,2})$`).exec(text.trim());
  if (!match) {
    return undefined;
  }
  const octets = match.slice(1, 5).map(Number);
  const bits = Number(match[5]);
  if (octets.some((octet) => octet > 255) || bits > 32) {
    return undefined;
  }
  const ip = ((octets[0] * 256 + octets[1]) * 256 + octets[2]) * 256 + octets[3];
  const size = 2 ** (32 - bits);
  const start = ip - (ip % size);
  return { start, end: start + size - 1, bits };
}

export function formatCidr(start: number, bits: number): string {
  return [24, 16, 8, 0].map((shift) => Math.floor(start / 2 ** shift) % 256).join(".") + `/${bits}`;
}

export function contains(outer: Range, inner: Range): boolean {
  return inner.bits >= outer.bits && inner.start >= outer.start && inner.end <= outer.end;
}

export function overlaps(a: Range, b: Range): boolean {
  return a.start <= b.end && b.start <= a.end;
}

// nextFreeBlock suggests the first /24 inside the VPC (after its first /24, unless the VPC is a single /24
// or smaller) that overlaps none of the taken ranges. With a VPC smaller than /24 it suggests the VPC itself
// when nothing is taken.
export function nextFreeBlock(vpc: Range | undefined, taken: Array<Range | undefined>): string {
  if (!vpc) {
    return "";
  }
  const used = taken.filter((range): range is Range => range !== undefined);
  const bits = Math.max(24, vpc.bits);
  const size = 2 ** (32 - bits);
  const first = vpc.bits < 24 ? vpc.start + size : vpc.start;
  for (let start = first; start + size - 1 <= vpc.end; start += size) {
    const block = { start, end: start + size - 1, bits };
    if (!used.some((range) => overlaps(range, block))) {
      return formatCidr(start, bits);
    }
  }
  return "";
}

// isHostOf says whether text is an address a host in the range can have: not its first or last one.
export function isHostOf(text: string, range: Range | undefined): boolean {
  const address = parseCidr(`${text}/32`);
  return address !== undefined && range !== undefined && address.start > range.start && address.start < range.end;
}
