// Create / edit one DHCP scope. Saving changes DCIM only; pushing to Kea is
// a separate, confirmed step.
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { toast } from 'sonner';

import Button from '@cloudscape-design/components/button';
import Checkbox from '@cloudscape-design/components/checkbox';
import ColumnLayout from '@cloudscape-design/components/column-layout';
import Form from '@cloudscape-design/components/form';
import FormField from '@cloudscape-design/components/form-field';
import Input from '@cloudscape-design/components/input';
import Modal from '@cloudscape-design/components/modal';
import SegmentedControl from '@cloudscape-design/components/segmented-control';
import Select, { type SelectProps } from '@cloudscape-design/components/select';
import SpaceBetween from '@cloudscape-design/components/space-between';

import { http } from '@/lib/http';
import {
  changedFields, parseCidr, scopeBody, scopeToForm, validateScope,
  type DhcpScope, type DhcpServer, type FormErrors, type IpFamily,
  type PdPoolRow, type PoolRow, type ReservationRow, type ScopeForm,
} from '@/lib/dhcp';
import { OptionsField, RowsEditor, TimersField } from './fields';
import { errorText, fetchAll, recheckDrift, useScopeTemplates, type DhcpCaps } from './shared';

type Subnet = { id: string; prefix: string; name: string | null };
const NONE: SelectProps.Option = { value: '', label: 'None' };

export function ScopeModal({ server, scope, caps, onClose, onSaved }: {
  server: DhcpServer; scope?: DhcpScope; caps: DhcpCaps;
  onClose: () => void; onSaved: (saved: DhcpScope) => Promise<void>;
}) {
  const [form, setForm] = useState<ScopeForm>(() => scopeToForm(scope));
  const [errors, setErrors] = useState<FormErrors>({});
  const [saving, setSaving] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);
  const patch = (p: Partial<ScopeForm>) => setForm((f) => ({ ...f, ...p }));

  const subnets = useQuery({
    queryKey: ['dhcp', 'subnets', server.fabric_id],
    queryFn: () => fetchAll<Subnet>('/ipam/subnets', { fabric_id: server.fabric_id }),
  });
  const templates = useScopeTemplates(caps.templateRead, server.fabric_id);

  const subnetOptions = [NONE, ...(subnets.data ?? [])
    .filter((s) => parseCidr(s.prefix)?.family === form.ip_family)
    .map((s) => ({ value: s.id, label: s.prefix, description: s.name ?? undefined }))];
  const templateOptions = [NONE, ...(templates.data ?? [])
    .filter((t) => t.ip_family === form.ip_family)
    .map((t) => ({ value: t.id, label: t.name }))];
  // A linked record the caller cannot list still has to show as linked.
  const selected = (options: SelectProps.Option[], id: string | null) =>
    options.find((o) => o.value === (id ?? '')) ?? { value: id ?? '', label: id ?? '' };

  async function save() {
    const errs = validateScope(form);
    setErrors(errs);
    if (Object.keys(errs).length > 0) return;
    setSaving(true);
    setFailure(null);
    try {
      let saved: DhcpScope;
      if (scope) {
        const changes = changedFields(scopeBody(scopeToForm(scope)), scopeBody(form));
        saved = (await http.patch<DhcpScope>(`/ipam/dhcp/scopes/${scope.id}`, changes)).data;
        if (scope.kea_subnet_id !== null) await recheckDrift(scope.id);
      } else {
        saved = (await http.post<DhcpScope>(`/ipam/dhcp/servers/${server.id}/scopes`, {
          ...scopeBody(form), dhcp_server_id: server.id,
          ip_family: form.ip_family, prefix: form.prefix.trim(),
        })).data;
      }
      toast.success('Scope saved in DCIM. Push it to update Kea.');
      await onSaved(saved);
    } catch (err: any) {
      setFailure(err?.statusCode === 409 && !scope
        ? 'This server already has a scope for that prefix. If it was deleted, turn on “Show deleted” and restore it.'
        : errorText(err));
      setSaving(false);
    }
  }

  const v4 = form.ip_family === 4;
  return (
    <Modal visible size="max" onDismiss={onClose} header={scope ? `Edit scope ${scope.name}` : `Add scope to ${server.name}`}>
      <form onSubmit={(e) => { e.preventDefault(); void save(); }}>
        <Form
          errorText={failure ?? (Object.keys(errors).length > 0 ? 'Fix the highlighted fields.' : undefined)}
          actions={
            <SpaceBetween direction="horizontal" size="xs">
              <Button formAction="none" variant="link" onClick={onClose}>Cancel</Button>
              <Button variant="primary" loading={saving}>{scope ? 'Save scope' : 'Add scope'}</Button>
            </SpaceBetween>
          }
        >
          <SpaceBetween size="l">
            <ColumnLayout columns={2}>
              <FormField label="Name" errorText={errors.name}>
                <Input value={form.name} onChange={({ detail }) => patch({ name: detail.value })} />
              </FormField>
              <FormField label="Description" errorText={errors.description}>
                <Input value={form.description} onChange={({ detail }) => patch({ description: detail.value })} />
              </FormField>
              {!scope && (
                <FormField label="Family">
                  <SegmentedControl
                    label="Family"
                    selectedId={String(form.ip_family)}
                    options={[{ id: '4', text: 'IPv4' }, { id: '6', text: 'IPv6' }]}
                    onChange={({ detail }) => patch({
                      ip_family: Number(detail.selectedId) as IpFamily, subnet_id: null, template_id: null,
                    })}
                  />
                </FormField>
              )}
              <FormField
                label="IPAM subnet"
                description="Needed to check reservations against IPAM."
                errorText={subnets.isError ? 'Could not load subnets' : undefined}
              >
                <Select
                  filteringType="auto"
                  statusType={subnets.isLoading ? 'loading' : 'finished'}
                  options={subnetOptions}
                  selectedOption={selected(subnetOptions, form.subnet_id)}
                  onChange={({ detail }) => {
                    const id = detail.selectedOption.value || null;
                    const prefix = subnets.data?.find((s) => s.id === id)?.prefix;
                    patch({ subnet_id: id, ...(!scope && prefix ? { prefix } : {}) });
                  }}
                  expandToViewport
                />
              </FormField>
              <FormField
                label="Prefix" errorText={errors.prefix}
                description={scope ? 'Fixed once the scope exists.' : 'Cannot be changed later.'}
              >
                <Input
                  value={form.prefix} disabled={!!scope}
                  placeholder={v4 ? '10.0.1.0/24' : '2001:db8:1::/64'}
                  onChange={({ detail }) => patch({ prefix: detail.value })}
                />
              </FormField>
              <FormField
                label="Template" description="Supplies options and timers this scope does not set."
                errorText={templates.isError ? 'Could not load templates' : undefined}
              >
                <Select
                  options={templateOptions}
                  selectedOption={selected(templateOptions, form.template_id)}
                  onChange={({ detail }) => patch({ template_id: detail.selectedOption.value || null })}
                  expandToViewport
                />
              </FormField>
            </ColumnLayout>
            <Checkbox
              checked={form.enabled}
              onChange={({ detail }) => patch({ enabled: detail.checked })}
              description="A disabled scope is skipped by bulk pushes. Disabling does not remove it from Kea."
            >
              Enabled
            </Checkbox>
            <FormField label="Address pools" stretch>
              <RowsEditor<PoolRow>
                name="pools" noun="pool" rows={form.pools} errors={errors}
                blank={{ first: '', last: '' }} onChange={(pools) => patch({ pools })}
                columns={[
                  { key: 'first', label: 'First address', placeholder: v4 ? '10.0.1.50' : '2001:db8:1::1000' },
                  { key: 'last', label: 'Last address', placeholder: v4 ? '10.0.1.200' : '2001:db8:1::1fff' },
                ]}
              />
            </FormField>
            {!v4 && (
              <FormField label="Prefix delegation pools" stretch>
                <RowsEditor<PdPoolRow>
                  name="pd_pools" noun="delegation pool" rows={form.pd_pools} errors={errors}
                  blank={{ prefix: '', delegated_len: '' }} onChange={(pd_pools) => patch({ pd_pools })}
                  columns={[
                    { key: 'prefix', label: 'Prefix', placeholder: '2001:db8:f000::/36' },
                    { key: 'delegated_len', label: 'Delegated length', placeholder: '56' },
                  ]}
                />
              </FormField>
            )}
            <FormField label="Reservations" stretch>
              <RowsEditor<ReservationRow>
                name="reservations" noun="reservation" rows={form.reservations} errors={errors}
                blank={{ identifier: '', ip: '', hostname: '' }} onChange={(reservations) => patch({ reservations })}
                columns={[
                  { key: 'identifier', label: v4 ? 'MAC' : 'DUID', placeholder: v4 ? '00:11:22:33:44:55' : '00:03:00:01:00:11:22:33:44:55' },
                  { key: 'ip', label: 'IP address', placeholder: v4 ? '10.0.1.10' : '2001:db8:1::10' },
                  { key: 'hostname', label: 'Hostname (optional)' },
                ]}
              />
            </FormField>
            <FormField label="DHCP options" stretch>
              <OptionsField rows={form.options} errors={errors} onChange={(options) => patch({ options })} />
            </FormField>
            <TimersField form={form} errors={errors} onChange={patch} fallback={{ valid: 'From template, else 3600', other: 'From template, else Kea default' }} />
          </SpaceBetween>
        </Form>
      </form>
    </Modal>
  );
}
