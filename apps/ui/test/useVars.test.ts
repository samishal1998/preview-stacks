import { expect, test } from 'bun:test';
import { namedCount } from '../src/composables/useVars';

// The editor always keeps one blank row; the Config tab's count must not include it.
// negative control: make namedCount return `pairs.length` and both expectations fail.
test('namedCount ignores blank editor rows', () => {
  expect(namedCount([{ k: '', v: '' }])).toBe(0);
  expect(namedCount([{ k: 'PR', v: '7' }, { k: 'REGION', v: 'eu' }, { k: '', v: '' }])).toBe(2);
});
