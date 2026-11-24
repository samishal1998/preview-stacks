/**
 * What the gates say when they go red: the ratchet names the failed test and carries bun's error
 * block, and the self-diff prints the place where the two traces part.
 *
 * Pure, so every test is skipIf(NO_CLI): against the null server a pure test would pass, and
 * vacuity counts that as a test that asserts nothing.
 */
import { expect, test } from 'bun:test';
import { firstDiffWindow } from '../harness/diff.ts';
import { NO_CLI } from '../harness/impl.ts';
import { failureReport, parseJunit } from './junit.ts';

// bun 1.3.12 (the pinned CI runtime) writes an EMPTY <failure/>, so the junit file alone cannot say
// why a test failed. Its stderr can.
const XML = `<testsuites name="bun test" tests="2" failures="1">
  <testsuite name="test/a.test.ts" file="test/a.test.ts" tests="2" failures="1">
    <testsuite name="grp" file="test/a.test.ts" line="2" tests="2" failures="1">
      <testcase name="ok one" classname="grp" time="0" file="test/a.test.ts" line="3" assertions="1" />
      <testcase name="bad &quot;one&quot; &lt;x&gt;" classname="grp" time="0" file="test/a.test.ts" line="4" assertions="1">
        <failure type="AssertionError" />
      </testcase>
    </testsuite>
  </testsuite>
</testsuites>`;
const STDERR = [
  '',
  'test/a.test.ts:',
  '(pass) grp > ok one',
  '(pass) grp > timed [0.02ms]',
  '\x1b[0m\x1b[32m(pass)\x1b[0m grp > coloured',
  'error: expect(received).toEqual(expected)',
  '- Expected  - 1',
  '+ Received  + 1',
  '(fail) grp > bad "one" <x>',
  '',
  ' 1 pass',
  ' 1 fail',
].join('\n');

test.skipIf(NO_CLI)('a failed test is named, with the error bun printed and without the passes', () => {
  const r = failureReport(parseJunit(XML), STDERR);
  expect(r.failed).toEqual(['test/a.test.ts  grp > bad "one" <x>']);
  expect(r.log).toContain('error: expect(received).toEqual(expected)\n- Expected  - 1\n+ Received  + 1\n(fail) grp > bad "one" <x>');
  expect(r.log).not.toContain('(pass)');
});

test.skipIf(NO_CLI)('a run with no failed test names none', () => {
  expect(failureReport(parseJunit(XML.replace(/<testcase name="bad[\s\S]*?<\/testcase>/, '')), STDERR).failed).toEqual([]);
});

test.skipIf(NO_CLI)('a difference past the old 600-character cut is inside both printed windows', () => {
  const same = 'x'.repeat(900);
  const w = firstDiffWindow(`${same}LEFT-tail`, `${same}RIGHT-tail`);
  expect(w.a).not.toBe(w.b);
  expect(w.at).toBe(900);
  expect(w.a).toContain('LEFT-tail');
  expect(w.b).toContain('RIGHT-tail');
  expect(w.a.length).toBeLessThanOrEqual(601);
});

test.skipIf(NO_CLI)('one trace ending early differs where the shorter one stops', () => {
  const w = firstDiffWindow('abc', 'abcdef');
  expect(w.at).toBe(3);
  expect(w.a).toBe('abc');
  expect(w.b).toBe('abcdef');
});
