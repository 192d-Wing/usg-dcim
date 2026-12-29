import { describe, expect, test } from 'vitest';
import { orgIdOf, orgOptions, selectedOrgOption } from './bgp-asns';

const KNOWN = { id: '11111111-aaaa-4aaa-8aaa-111111111111', name: 'Example Corp', arin_org_id: 'EXAMPLE-1' };
const PLAIN = { id: '22222222-bbbb-4bbb-8bbb-222222222222', name: 'Plain', arin_org_id: null };
const HIDDEN = '33333333-cccc-4ccc-8ccc-333333333333';

/** What the form shows and what it would send, for an owner and a list. */
function form(orgs: Parameters<typeof orgOptions>[0], owner: string | null) {
  const shown = selectedOrgOption(orgOptions(orgs, [owner]), owner);
  return { label: shown?.label, sent: shown && orgIdOf(shown) };
}

describe('owner in the ASN form', () => {
  test('an organization that is not in the list stays selected and is sent unchanged', () => {
    expect(form([KNOWN, PLAIN], HIDDEN)).toEqual({ label: '33333333…', sent: HIDDEN });
  });

  test('an empty list (loading, failed, nothing permitted) does not clear the owner', () => {
    expect(form([], KNOWN.id)).toEqual({ label: '11111111…', sent: KNOWN.id });
  });

  test('a list that arrives later changes the label, not the owner', () => {
    expect(form([KNOWN], KNOWN.id)).toEqual({ label: 'Example Corp (EXAMPLE-1)', sent: KNOWN.id });
    expect(form([PLAIN], PLAIN.id)).toEqual({ label: 'Plain', sent: PLAIN.id });
  });

  test('no owner is "(none)" and is sent as null', () => {
    expect(form([KNOWN], null)).toEqual({ label: '(none)', sent: null });
  });

  test('the original owner can be chosen again after picking another', () => {
    const options = orgOptions([KNOWN], [HIDDEN, KNOWN.id]);
    expect(options.map(orgIdOf)).toEqual([null, HIDDEN, KNOWN.id]);
  });

  test('each organization is offered once', () => {
    expect(orgOptions([KNOWN], [KNOWN.id, KNOWN.id]).map(orgIdOf)).toEqual([null, KNOWN.id]);
    expect(orgOptions([], [HIDDEN, HIDDEN]).map(orgIdOf)).toEqual([null, HIDDEN]);
  });
});
