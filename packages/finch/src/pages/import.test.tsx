import { expect, test, vi } from 'vitest';

vi.mock('@refinedev/core', () => ({ useGetIdentity: vi.fn(), useList: vi.fn() }));

const { bulkErrorText, fileRow, mapAssetRow } = await import('./import');
type Issue = import('./import').Issue;

const map = (cells: Record<string, string>) => {
  const issues: Issue[] = [];
  const body = mapAssetRow({ name: 'srv1', kind: 'server', ...cells }, 2, issues, { parentId: 's1' });
  return { body, issues };
};

test.each([
  ['face', ['front', 'rear']],
  ['mount', ['rack', 'vertical-left', 'vertical-right']],
  ['pdu_side', ['A', 'B', 'C']],
  ['lifecycle_state', ['planned', 'staged', 'active', 'maintenance', 'decommissioned', 'retired']],
])('%s takes the values of the database only', (col, allowed) => {
  for (const value of allowed) {
    const { body, issues } = map({ [col]: value });
    expect(issues).toEqual([]);
    expect(body).toMatchObject({ [col]: value });
  }
  expect(map({ [col]: 'Wrong' })).toEqual({
    body: null,
    issues: [{ row: 2, message: `FATAL ${col} "Wrong" is not one of: ${allowed.join(', ')}` }],
  });
});

test('every wrong value of a row is reported', () => {
  expect(map({ face: 'back', lifecycle_state: 'Active' }).issues).toHaveLength(2);
});

test('empty cells get the defaults', () => {
  expect(map({ face: '', mount: '', pdu_side: '', lifecycle_state: '' })).toMatchObject({
    issues: [], body: { face: 'front', mount: 'rack', pdu_side: null, lifecycle_state: 'active' },
  });
});

test('rows are numbered as in the file', () => {
  expect(fileRow(0)).toBe(2);
  expect(bulkErrorText({ row: 0, error: 'no' })).toBe('row 2: no');
  expect(bulkErrorText({ error: 'no' })).toBe('no');
});
