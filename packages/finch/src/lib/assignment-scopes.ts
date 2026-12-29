export type ScopeInput = { scope_type: string; target_id: string };

/** The limits to send when assigning a role, or null if one has no target
 *  yet. Leaving such a row out would save the role without that limit. */
export function scopesToSave(rows: ScopeInput[]): { scope_type: string; target_id: string | null }[] | null {
  if (rows.some((r) => r.scope_type !== 'global' && !r.target_id.trim())) return null;
  return rows.map((r) => ({
    scope_type: r.scope_type,
    target_id: r.scope_type === 'global' ? null : r.target_id.trim(),
  }));
}
