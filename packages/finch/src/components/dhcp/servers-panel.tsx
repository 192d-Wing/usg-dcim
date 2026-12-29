// Registered Kea servers, lease sync, and the fleet-wide drift summary.
import { useMemo, useState } from 'react';
import { toast } from 'sonner';

import Alert from '@cloudscape-design/components/alert';
import Box from '@cloudscape-design/components/box';
import Button from '@cloudscape-design/components/button';
import Checkbox from '@cloudscape-design/components/checkbox';
import ColumnLayout from '@cloudscape-design/components/column-layout';
import Container from '@cloudscape-design/components/container';
import Form from '@cloudscape-design/components/form';
import FormField from '@cloudscape-design/components/form-field';
import Header from '@cloudscape-design/components/header';
import Input from '@cloudscape-design/components/input';
import KeyValuePairs from '@cloudscape-design/components/key-value-pairs';
import Link from '@cloudscape-design/components/link';
import Modal from '@cloudscape-design/components/modal';
import Select from '@cloudscape-design/components/select';
import SpaceBetween from '@cloudscape-design/components/space-between';
import StatusIndicator from '@cloudscape-design/components/status-indicator';
import Table from '@cloudscape-design/components/table';

import { http, isAccessLost } from '@/lib/http';
import { formatDate } from '@/lib/utils';
import type { DhcpServer, DriftCounts, DriftSummary } from '@/lib/dhcp';
import {
  ConfirmModal, EmptyState, errorText, LoadError, MONO, PushStatus,
  useDhcpServers, useDriftSummary, useRefreshDhcp, type DhcpCaps, type Fabric,
} from './shared';

/** Scopes needing attention: anything whose last check was not in sync. */
function DriftCell({ counts }: { counts?: DriftCounts }) {
  if (!counts || counts.scopes_total === 0) return <>—</>;
  const n = (k: string) => counts.scope_counts[k] ?? 0;
  if (n('error')) return <StatusIndicator type="error">{n('error')} not checked</StatusIndicator>;
  if (n('drifted') + n('missing_from_kea')) {
    return <StatusIndicator type="warning">{n('drifted') + n('missing_from_kea')} differ</StatusIndicator>;
  }
  if (n('never_pushed')) return <StatusIndicator type="pending">{n('never_pushed')} not pushed</StatusIndicator>;
  return <StatusIndicator type="success">In sync</StatusIndicator>;
}

function FleetSummary({ summary }: { summary: DriftSummary }) {
  const { fleet } = summary;
  const n = (k: string) => fleet.scope_counts[k] ?? 0;
  return (
    <Container header={<Header variant="h3" description="From the last check of each scope.">Kea drift</Header>}>
      <KeyValuePairs
        columns={4}
        items={[
          { label: 'In sync', value: n('in_sync') },
          { label: 'Drifted', value: n('drifted') },
          { label: 'Missing from Kea', value: n('missing_from_kea') },
          { label: 'Not pushed', value: n('never_pushed') },
          { label: 'Check failed', value: n('error') },
          { label: 'Scopes', value: fleet.scopes_total },
          { label: 'Servers with drift', value: `${fleet.servers_with_drift} of ${fleet.servers_total}` },
          { label: 'Drift alerts firing', value: fleet.alerts_firing },
        ]}
      />
    </Container>
  );
}

export function ServersPanel({ caps, fabrics, onOpen }: {
  caps: DhcpCaps; fabrics: Fabric[]; onOpen: (serverId: string) => void;
}) {
  const servers = useDhcpServers();
  const summary = useDriftSummary(caps.scopeRead);
  const refresh = useRefreshDhcp();
  const [editing, setEditing] = useState<DhcpServer | 'new' | null>(null);
  const [deleting, setDeleting] = useState<DhcpServer | null>(null);
  const [syncing, setSyncing] = useState<string | null>(null);
  const fabricName = useMemo(() => new Map(fabrics.map((f) => [f.id, f.name])), [fabrics]);
  const drift = useMemo(
    () => new Map((summary.data?.servers ?? []).map((s) => [s.server_id, s])), [summary.data],
  );

  async function syncNow(s: DhcpServer) {
    setSyncing(s.id);
    try {
      const { data } = await http.post<{
        upserted: number; skipped_no_subnet: number; leases_seen: number; error: string | null;
      }>(`/ipam/dhcp/servers/${s.id}/sync`, {});
      if (data.error) toast.error(`Sync failed: ${data.error}`);
      else {
        toast.success(
          `Synced — ${data.upserted} upserted / ${data.leases_seen} seen / ${data.skipped_no_subnet} skipped`,
        );
      }
      await refresh();
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setSyncing(null);
    }
  }

  if (servers.isLoadingError || isAccessLost(servers.error)) return <LoadError what="DHCP servers" error={servers.error} onRetry={() => servers.refetch()} />;
  const items = servers.data ?? [];
  const hasActions = caps.serverUpdate || caps.serverDelete;
  const doomed = deleting ? drift.get(deleting.id)?.scopes_total ?? 0 : 0;

  return (
    <SpaceBetween size="m">
      {servers.isError && <LoadError what="DHCP servers" error={servers.error} onRetry={() => servers.refetch()} />}
      {summary.isError && <LoadError what="the drift summary" error={summary.error} onRetry={() => summary.refetch()} />}
      {summary.data && summary.data.fleet.scopes_total > 0 && <FleetSummary summary={summary.data} />}
      <Table<DhcpServer>
        variant="container"
        loading={servers.isLoading}
        loadingText="Loading DHCP servers…"
        items={items}
        trackBy="id"
        wrapLines
        header={
          <Header
            counter={`(${items.length})`}
            actions={caps.serverCreate && (
              <Button variant="primary" iconName="add-plus" onClick={() => setEditing('new')}>Add Kea server</Button>
            )}
          >
            DHCP servers
          </Header>
        }
        columnDefinitions={[
          {
            id: 'name', header: 'Name', isRowHeader: true, minWidth: 160,
            cell: (s) => (caps.scopeRead
              ? <Link onFollow={(e) => { e.preventDefault(); onOpen(s.id); }}>{s.name}</Link>
              : s.name),
          },
          { id: 'fabric', header: 'Fabric', cell: (s) => fabricName.get(s.fabric_id) ?? s.fabric_id },
          { id: 'kea_url', header: 'Control Agent URL', cell: (s) => <span style={{ ...MONO, overflowWrap: 'anywhere' }}>{s.kea_url}</span> },
          ...(caps.scopeRead ? [
            { id: 'scopes', header: 'Scopes', width: 90, cell: (s: DhcpServer) => drift.get(s.id)?.scopes_total ?? '—' },
            { id: 'drift', header: 'Kea drift', width: 160, cell: (s: DhcpServer) => <DriftCell counts={drift.get(s.id)} /> },
            {
              id: 'last_push', header: 'Last push', width: 170,
              cell: (s: DhcpServer) => {
                const d = drift.get(s.id);
                if (!d?.last_push_at) return 'never';
                return (
                  <SpaceBetween size="xxs">
                    <span>{formatDate(d.last_push_at)}</span>
                    {d.last_push_status && d.last_push_status !== 'ok' && <PushStatus status={d.last_push_status} />}
                  </SpaceBetween>
                );
              },
            },
          ] : []),
          {
            id: 'last_sync', header: 'Lease sync', width: 180,
            cell: (s) => (
              <SpaceBetween size="xxs">
                <span>{s.last_sync_at ? formatDate(s.last_sync_at) : 'never'}</span>
                {s.last_sync_lease_count !== null && (
                  <Box color="text-status-inactive" fontSize="body-s">{s.last_sync_lease_count} leases</Box>
                )}
                {s.last_sync_status === 'error' && <StatusIndicator type="error">{s.last_sync_error ?? 'Failed'}</StatusIndicator>}
                {!s.enabled && <StatusIndicator type="stopped">Disabled</StatusIndicator>}
              </SpaceBetween>
            ),
          },
          ...(hasActions ? [{
            id: 'actions', header: 'Actions', width: 130,
            cell: (s: DhcpServer) => (
              <SpaceBetween size="xxs" direction="horizontal">
                {caps.serverUpdate && (
                  <Button
                    iconName="refresh" variant="inline-icon" loading={syncing === s.id}
                    onClick={() => syncNow(s)} ariaLabel={`Sync leases from ${s.name}`}
                  />
                )}
                {caps.serverUpdate && (
                  <Button iconName="edit" variant="inline-icon" onClick={() => setEditing(s)} ariaLabel={`Edit ${s.name}`} />
                )}
                {caps.serverDelete && (
                  <Button iconName="remove" variant="inline-icon" onClick={() => setDeleting(s)} ariaLabel={`Delete ${s.name}`} />
                )}
              </SpaceBetween>
            ),
          }] : []),
        ]}
        empty={<EmptyState>No Kea servers registered.</EmptyState>}
      />
      {editing && (
        <ServerModal
          server={editing === 'new' ? undefined : editing}
          fabrics={fabrics}
          onClose={() => setEditing(null)}
          onSaved={async () => { setEditing(null); await refresh(); }}
        />
      )}
      {deleting && (
        <ConfirmModal
          title={`Delete DHCP server ${deleting.name}?`}
          confirmLabel="Delete server"
          onClose={() => setDeleting(null)}
          onConfirm={async () => {
            await http.delete(`/ipam/dhcp/servers/${deleting.id}`);
            toast.success('DHCP server removed');
            await refresh();
          }}
        >
          <Alert type="warning">
            This permanently deletes the server and its scopes from DCIM
            {doomed > 0 ? ` (${doomed} now)` : ''}. They cannot be restored.
            Kea itself keeps running with its current configuration.
          </Alert>
        </ConfirmModal>
      )}
    </SpaceBetween>
  );
}

function ServerModal({ server, fabrics, onClose, onSaved }: {
  server?: DhcpServer; fabrics: Fabric[]; onClose: () => void; onSaved: () => Promise<void>;
}) {
  const [name, setName] = useState(server?.name ?? '');
  const [fabricId, setFabricId] = useState(server?.fabric_id ?? '');
  const [keaUrl, setKeaUrl] = useState(server?.kea_url ?? '');
  const [username, setUsername] = useState(server?.auth_username ?? '');
  const [password, setPassword] = useState('');
  const [enabled, setEnabled] = useState(server?.enabled ?? true);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [failure, setFailure] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const fabricOptions = fabrics.map((f) => ({ value: f.id, label: f.name }));

  async function save() {
    const errs: Record<string, string> = {};
    if (!name.trim()) errs.name = 'Name required';
    if (!fabricId) errs.fabric = 'Fabric required';
    if (!/^https?:\/\/\S+$/.test(keaUrl.trim())) errs.kea_url = 'Enter an http:// or https:// URL';
    setErrors(errs);
    if (Object.keys(errs).length > 0) return;
    setSaving(true);
    setFailure(null);
    const body = {
      name: name.trim(), kea_url: keaUrl.trim(), auth_username: username.trim() || null, enabled,
      // On edit a blank password means "keep", so the key is left out.
      ...(password || !server ? { auth_password: password || null } : {}),
    };
    try {
      if (server) await http.patch(`/ipam/dhcp/servers/${server.id}`, body);
      else await http.post('/ipam/dhcp/servers', { ...body, fabric_id: fabricId });
      toast.success(server ? 'DHCP server saved' : 'DHCP server registered');
      await onSaved();
    } catch (err: any) {
      setFailure(err?.statusCode === 409 ? 'A DHCP server with that name already exists.' : errorText(err));
      setSaving(false);
    }
  }

  return (
    <Modal visible size="medium" onDismiss={onClose} header={server ? `Edit ${server.name}` : 'Register Kea DHCP server'}>
      <form onSubmit={(e) => { e.preventDefault(); void save(); }}>
        <Form
          errorText={failure ?? undefined}
          actions={
            <SpaceBetween direction="horizontal" size="xs">
              <Button formAction="none" variant="link" onClick={onClose}>Cancel</Button>
              <Button variant="primary" loading={saving}>{server ? 'Save server' : 'Register'}</Button>
            </SpaceBetween>
          }
        >
          <SpaceBetween size="m">
            <FormField label="Name" errorText={errors.name}>
              <Input value={name} onChange={({ detail }) => setName(detail.value)} placeholder="e.g. kea-prod-east" />
            </FormField>
            <FormField label="Fabric" errorText={errors.fabric}>
              <Select
                disabled={!!server} placeholder="Pick a fabric" options={fabricOptions}
                selectedOption={fabricOptions.find((o) => o.value === fabricId) ?? null}
                onChange={({ detail }) => setFabricId(detail.selectedOption.value ?? '')}
                expandToViewport
              />
            </FormField>
            <FormField label="Kea Control Agent URL" errorText={errors.kea_url}>
              <Input value={keaUrl} onChange={({ detail }) => setKeaUrl(detail.value)} placeholder="http://kea-ctrl-agent:8000" />
            </FormField>
            <ColumnLayout columns={2}>
              <FormField label="Username (optional)">
                <Input value={username} autoComplete={false} onChange={({ detail }) => setUsername(detail.value)} />
              </FormField>
              <FormField label="Password (optional)" description={server ? 'Leave blank to keep the current one.' : undefined}>
                <Input type="password" value={password} autoComplete="new-password" onChange={({ detail }) => setPassword(detail.value)} />
              </FormField>
            </ColumnLayout>
            <Checkbox checked={enabled} onChange={({ detail }) => setEnabled(detail.checked)}>
              Enabled (sync leases every 5 minutes and allow pushes)
            </Checkbox>
            {server && !enabled && <Box color="text-status-inactive">Disabling stops syncs and pushes. Kea keeps serving clients.</Box>}
          </SpaceBetween>
        </Form>
      </form>
    </Modal>
  );
}
