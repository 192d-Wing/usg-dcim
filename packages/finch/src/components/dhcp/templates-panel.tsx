// Scope templates: options and timers that scopes inherit.
import { useMemo, useState } from 'react';
import { toast } from 'sonner';

import Alert from '@cloudscape-design/components/alert';
import Button from '@cloudscape-design/components/button';
import Form from '@cloudscape-design/components/form';
import FormField from '@cloudscape-design/components/form-field';
import Header from '@cloudscape-design/components/header';
import Input from '@cloudscape-design/components/input';
import Modal from '@cloudscape-design/components/modal';
import SegmentedControl from '@cloudscape-design/components/segmented-control';
import Select from '@cloudscape-design/components/select';
import SpaceBetween from '@cloudscape-design/components/space-between';
import Table from '@cloudscape-design/components/table';

import { http, isAccessLost } from '@/lib/http';
import {
  changedFields, templateBody, templateToForm, validateTemplate,
  type DhcpScopeTemplate, type FormErrors, type IpFamily, type TemplateForm,
} from '@/lib/dhcp';
import { OptionsField, TimersField } from './fields';
import {
  ConfirmModal, EmptyState, errorText, LoadError, useRefreshDhcp, useScopeTemplates,
  type DhcpCaps, type Fabric,
} from './shared';

export function TemplatesPanel({ caps, fabrics, defaultFabricId }: {
  caps: DhcpCaps; fabrics: Fabric[]; defaultFabricId: string | null;
}) {
  const templates = useScopeTemplates(caps.templateRead);
  const refresh = useRefreshDhcp();
  const fabricName = useMemo(() => new Map(fabrics.map((f) => [f.id, f.name])), [fabrics]);
  const [editing, setEditing] = useState<DhcpScopeTemplate | 'new' | null>(null);
  const [deleting, setDeleting] = useState<DhcpScopeTemplate | null>(null);

  if (templates.isLoadingError || isAccessLost(templates.error)) {
    return <LoadError what="scope templates" error={templates.error} onRetry={() => templates.refetch()} />;
  }
  const items = templates.data ?? [];
  return (
    <>
      {templates.isError && <LoadError what="scope templates" error={templates.error} onRetry={() => templates.refetch()} />}
      <Table<DhcpScopeTemplate>
        variant="container"
        loading={templates.isLoading}
        loadingText="Loading scope templates…"
        items={items}
        trackBy="id"
        header={
          <Header
            counter={`(${items.length})`}
            description="Options and timers that scopes inherit. A value set on the scope wins."
            actions={caps.templateCreate && (
              <Button variant="primary" iconName="add-plus" onClick={() => setEditing('new')}>
                Add template
              </Button>
            )}
          >
            Scope templates
          </Header>
        }
        columnDefinitions={[
          { id: 'name', header: 'Name', cell: (t) => t.name, isRowHeader: true },
          { id: 'fabric', header: 'Fabric', cell: (t) => fabricName.get(t.fabric_id) ?? t.fabric_id },
          { id: 'family', header: 'Family', cell: (t) => `IPv${t.ip_family}` },
          { id: 'options', header: 'Options', cell: (t) => t.options.length },
          {
            id: 'lifetime', header: 'Valid lifetime',
            cell: (t) => (t.valid_lifetime_seconds === null ? '—' : `${t.valid_lifetime_seconds} s`),
          },
          { id: 'description', header: 'Description', cell: (t) => t.description ?? '—' },
          ...(caps.templateUpdate || caps.templateDelete ? [{
            id: 'actions', header: 'Actions', width: 110,
            cell: (t: DhcpScopeTemplate) => (
              <SpaceBetween size="xxs" direction="horizontal">
                {caps.templateUpdate && (
                  <Button iconName="edit" variant="inline-icon" ariaLabel={`Edit ${t.name}`} onClick={() => setEditing(t)} />
                )}
                {caps.templateDelete && (
                  <Button iconName="remove" variant="inline-icon" ariaLabel={`Delete ${t.name}`} onClick={() => setDeleting(t)} />
                )}
              </SpaceBetween>
            ),
          }] : []),
        ]}
        empty={<EmptyState>No scope templates.</EmptyState>}
      />
      {editing && (
        <TemplateModal
          template={editing === 'new' ? undefined : editing}
          fabrics={fabrics}
          defaultFabricId={defaultFabricId}
          onClose={() => setEditing(null)}
          onSaved={async () => { setEditing(null); await refresh(); }}
        />
      )}
      {deleting && (
        <ConfirmModal
          title={`Delete template ${deleting.name}?`}
          confirmLabel="Delete template"
          onClose={() => setDeleting(null)}
          onConfirm={async () => {
            await http.delete(`/ipam/dhcp/scope-templates/${deleting.id}`);
            toast.success('Template deleted');
            await refresh();
          }}
        >
          <Alert type="warning">
            Scopes using this template keep working but lose its options and timers.
            Kea changes the next time those scopes are pushed.
          </Alert>
        </ConfirmModal>
      )}
    </>
  );
}

function TemplateModal({ template, fabrics, defaultFabricId, onClose, onSaved }: {
  template?: DhcpScopeTemplate; fabrics: Fabric[]; defaultFabricId: string | null;
  onClose: () => void; onSaved: () => Promise<void>;
}) {
  const [form, setForm] = useState<TemplateForm>(() => templateToForm(template));
  const [fabricId, setFabricId] = useState(template?.fabric_id ?? defaultFabricId ?? '');
  const [errors, setErrors] = useState<FormErrors>({});
  const [saving, setSaving] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const patch = (p: Partial<TemplateForm>) => setForm((f) => ({ ...f, ...p }));
  const fabricOptions = fabrics.map((f) => ({ value: f.id, label: f.name }));

  async function save() {
    const errs = validateTemplate(form);
    if (!fabricId) errs.fabric = 'Fabric required';
    setErrors(errs);
    if (Object.keys(errs).length > 0) return;
    setSaving(true);
    setFailure(null);
    try {
      if (template) {
        await http.patch(
          `/ipam/dhcp/scope-templates/${template.id}`,
          changedFields(templateBody(templateToForm(template)), templateBody(form)),
        );
        toast.success('Template saved. Check drift on its servers to see which scopes need a push.');
      } else {
        await http.post('/ipam/dhcp/scope-templates', {
          ...templateBody(form), fabric_id: fabricId, ip_family: form.ip_family,
        });
        toast.success('Template added');
      }
      await onSaved();
    } catch (err: any) {
      setFailure(err?.statusCode === 409 ? 'This fabric already has a template with that name.' : errorText(err));
      setSaving(false);
    }
  }

  return (
    <Modal visible size="large" onDismiss={onClose} header={template ? `Edit template ${template.name}` : 'Add scope template'}>
      <form onSubmit={(e) => { e.preventDefault(); void save(); }}>
        <Form
          errorText={failure ?? undefined}
          actions={
            <SpaceBetween direction="horizontal" size="xs">
              <Button formAction="none" variant="link" onClick={onClose}>Cancel</Button>
              <Button variant="primary" loading={saving}>{template ? 'Save template' : 'Add template'}</Button>
            </SpaceBetween>
          }
        >
          <SpaceBetween size="m">
            <FormField label="Name" errorText={errors.name}>
              <Input value={form.name} onChange={({ detail }) => patch({ name: detail.value })} />
            </FormField>
            <FormField label="Fabric" errorText={errors.fabric}>
              <Select
                disabled={!!template}
                placeholder="Pick a fabric"
                options={fabricOptions}
                selectedOption={fabricOptions.find((o) => o.value === fabricId) ?? null}
                onChange={({ detail }) => setFabricId(detail.selectedOption.value ?? '')}
                expandToViewport
              />
            </FormField>
            {!template && (
              <FormField label="Family">
                <SegmentedControl
                  label="Family"
                  selectedId={String(form.ip_family)}
                  options={[{ id: '4', text: 'IPv4' }, { id: '6', text: 'IPv6' }]}
                  onChange={({ detail }) => patch({ ip_family: Number(detail.selectedId) as IpFamily })}
                />
              </FormField>
            )}
            <FormField label="Description" errorText={errors.description}>
              <Input value={form.description} onChange={({ detail }) => patch({ description: detail.value })} />
            </FormField>
            <TimersField form={form} errors={errors} onChange={patch} fallback={{ valid: 'Not set', other: 'Not set' }} />
            <FormField label="DHCP options" stretch>
              <OptionsField rows={form.options} errors={errors} onChange={(options) => patch({ options })} />
            </FormField>
          </SpaceBetween>
        </Form>
      </form>
    </Modal>
  );
}
