import { expect, test } from 'vitest';
import { scopesToSave } from './assignment-scopes';

test('sends every limit, and no target for global', () => {
  expect(scopesToSave([])).toEqual([]);
  expect(scopesToSave([
    { scope_type: 'global', target_id: '' },
    { scope_type: 'site', target_id: ' id-1 ' },
  ])).toEqual([
    { scope_type: 'global', target_id: null },
    { scope_type: 'site', target_id: 'id-1' },
  ]);
});

test.each(['', '  '])('refuses a limit with target %j instead of leaving it out', (target_id) => {
  expect(scopesToSave([
    { scope_type: 'region', target_id: 'id-1' },
    { scope_type: 'site', target_id },
  ])).toBeNull();
});
