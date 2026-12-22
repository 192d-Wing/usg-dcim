// Form sections shared by the scope and scope-template editors.
import AttributeEditor from '@cloudscape-design/components/attribute-editor';
import ColumnLayout from '@cloudscape-design/components/column-layout';
import FormField from '@cloudscape-design/components/form-field';
import Input from '@cloudscape-design/components/input';

import type { FormErrors, OptionRow, TemplateForm } from '@/lib/dhcp';

type Column<T> = { key: keyof T & string; label: string; placeholder?: string };

/** Editable list of rows. `name` prefixes the row's keys in `errors`. */
export function RowsEditor<T extends object>({
  name, noun, columns, rows, blank, errors, onChange,
}: {
  name: string; noun: string; columns: Column<T>[]; rows: T[]; blank: T;
  errors: FormErrors; onChange: (rows: T[]) => void;
}) {
  return (
    <AttributeEditor<T>
      items={rows}
      addButtonText={`Add ${noun}`}
      removeButtonText="Remove"
      removeButtonAriaLabel={(_item) => `Remove ${noun}`}
      empty={`No ${noun}s.`}
      onAddButtonClick={() => onChange([...rows, blank])}
      onRemoveButtonClick={({ detail }) => onChange(rows.filter((_, i) => i !== detail.itemIndex))}
      definition={columns.map((c) => ({
        label: c.label,
        errorText: (_item: T, i: number) => errors[`${name}.${i}.${c.key}`],
        control: (item: T, i: number) => (
          <Input
            value={String(item[c.key] ?? '')}
            placeholder={c.placeholder}
            ariaLabel={`${noun} ${i + 1} ${c.label}`}
            onChange={({ detail }) => onChange(
              rows.map((r, j) => (j === i ? { ...r, [c.key]: detail.value } : r)),
            )}
          />
        ),
      }))}
    />
  );
}

export function OptionsField({ rows, errors, onChange }: {
  rows: OptionRow[]; errors: FormErrors; onChange: (rows: OptionRow[]) => void;
}) {
  return (
    <RowsEditor<OptionRow>
      name="options" noun="option" rows={rows} errors={errors} onChange={onChange}
      blank={{ name: '', code: '', data: '', space: '' }}
      columns={[
        { key: 'name', label: 'Name', placeholder: 'domain-name-servers' },
        { key: 'code', label: 'Code', placeholder: '6' },
        { key: 'data', label: 'Value', placeholder: '10.0.0.53, 10.0.0.54' },
        { key: 'space', label: 'Space', placeholder: 'default' },
      ]}
    />
  );
}

export function TimersField({ form, errors, onChange, fallback }: {
  form: TemplateForm; errors: FormErrors; fallback: { valid: string; other: string };
  onChange: (patch: Partial<TemplateForm>) => void;
}) {
  const fields = [
    { key: 'valid', label: 'Valid lifetime (seconds)' },
    { key: 'renew', label: 'Renew timer (seconds)' },
    { key: 'rebind', label: 'Rebind timer (seconds)' },
    ...(form.ip_family === 6 ? [{ key: 'preferred', label: 'Preferred lifetime (seconds)' }] : []),
  ] as { key: 'valid' | 'renew' | 'rebind' | 'preferred'; label: string }[];
  return (
    <ColumnLayout columns={2}>
      {fields.map((f) => (
        <FormField key={f.key} label={f.label} errorText={errors[f.key]}>
          <Input
            value={form[f.key]} inputMode="numeric" placeholder={f.key === 'valid' ? fallback.valid : fallback.other}
            onChange={({ detail }) => onChange({ [f.key]: detail.value })}
          />
        </FormField>
      ))}
    </ColumnLayout>
  );
}
