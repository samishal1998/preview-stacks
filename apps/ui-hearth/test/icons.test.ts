import { describe, expect, test } from 'bun:test';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { iconNames } from '@hearth-ui/vue';

// HIcon draws `apps` for a name it does not know and says nothing, so a typo ships as a grid icon.
// This reads every icon name the source writes down and checks it against the installed set.

const SRC = join(import.meta.dir, '..', 'src');

function files(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    return e.isDirectory() ? files(p) : /\.(vue|ts)$/.test(e.name) ? [p] : [];
  });
}

/** The names an icon expression can evaluate to: a literal, or the branches of a ternary. */
export function namesIn(expr: string): string[] {
  const literal = /^\s*'([a-z-]+)'\s*$/.exec(expr);
  if (literal) return [literal[1]];
  return [...expr.matchAll(/[?:]\s*'([a-z-]+)'/g)].map((m) => m[1]);
}

export function iconsIn(source: string): string[] {
  const out: string[] = [];
  // icon="x", leading-icon="x", trailing-icon="x"
  for (const m of source.matchAll(/(?<![:\w-])(?:leading-|trailing-)?icon="([a-z-]+)"/g)) out.push(m[1]);
  // :icon="cond ? 'x' : 'y'"
  for (const m of source.matchAll(/:(?:leading-|trailing-)?icon="([^"]+)"/g)) out.push(...namesIn(m[1]));
  // icon: 'x' and icon: cond ? 'x' : 'y' in an object literal
  for (const m of source.matchAll(/\bicon:\s*([^,}\n]+)/g)) out.push(...namesIn(m[1]));
  return out;
}

describe('icons', () => {
  test('the scan reads literals, bound ternaries and object properties', () => {
    expect(iconsIn(`<HButton icon="refresh" /><HInput leading-icon="search" trailing-icon="right" />`)).toEqual(['refresh', 'search', 'right']);
    expect(iconsIn(`<HButton :icon="primary === 'wake' ? 'sun' : 'play'" />`)).toEqual(['sun', 'play']);
    expect(iconsIn(`{ id: 'a', icon: 'home' }, { icon: n?.enabled ? 'pause' : 'play' }, { icon: i.icon }`)).toEqual(['home', 'pause', 'play']);
  });

  test('every icon name in src is one Hearth draws', () => {
    const known = new Set<string>(iconNames);
    const used = files(SRC).flatMap((f) => iconsIn(readFileSync(f, 'utf8')).map((name) => ({ name, f })));
    // Not vacuous: the app names dozens of icons, ternary branches among them.
    expect(used.length).toBeGreaterThan(80);
    expect(used.map((u) => u.name)).toContain('pause');
    expect(used.filter((u) => !known.has(u.name)).map((u) => `${u.name} in ${u.f.slice(SRC.length + 1)}`)).toEqual([]);
  });
});
