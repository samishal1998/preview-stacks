import { expect, test } from 'bun:test';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

// docs/ui-rules.md: a destructive row action uses ActionButton's `confirm`. A restart drops connections.
// negative control: drop `confirm="Restart it?"` from RuntimeTab.vue and this fails naming it.
test('every Restart button asks first', () => {
  const src = join(import.meta.dir, '../src');
  const files = readdirSync(src, { recursive: true }).map(String).filter((f) => f.endsWith('.vue'));
  const found: string[] = [];
  const missing: string[] = [];
  for (const f of files) {
    const tags = readFileSync(join(src, f), 'utf8').match(/<ActionButton\b(?:[^>"]|"[^"]*")*>\s*Restart\s*<\/ActionButton>/g);
    for (const tag of tags ?? []) {
      found.push(f);
      if (!/\sconfirm=|\s:confirm=/.test(tag) || !tag.includes('@run=')) missing.push(f);
    }
  }
  expect(found.length).toBeGreaterThanOrEqual(2); // the scan still finds them
  expect(missing).toEqual([]);
});
