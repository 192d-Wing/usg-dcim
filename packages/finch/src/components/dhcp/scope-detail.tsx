// One scope: configuration, live comparison with Kea, push history and the
// reservation check against IPAM.
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { toast } from 'sonner';

import Alert from '@cloudscape-design/components/alert';
import Box from '@cloudscape-design/components/box';
import Button from '@cloudscape-design/components/button';
import Container from '@cloudscape-design/components/container';
import Header from '@cloudscape-design/components/header';
import KeyValuePairs from '@cloudscape-design/components/key-value-pairs';
import SpaceBetween from '@cloudscape-design/components/space-between';
import StatusIndicator, { type StatusIndicatorProps } from '@cloudscape-design/components/status-indicator';
import Table from '@cloudscape-design/components/table';
import Tabs from '@cloudscape-design/components/tabs';

import { http, isAccessLost } from '@/lib/http';
import { formatDate } from '@/lib/utils';
import {
  driftStatus, isLeaseOnly, isSyncable,
  type DhcpReservation, type DhcpScope, type DhcpServer, type PushHistoryEntry,
  type ReconcileReport, type ReconcileSyncReport,
} from '@/lib/dhcp';
import { DiffView, PushScopeDialog, useScopeDiff } from './push-dialogs';
import { DeleteScopeDialog, RestoreScopeDialog } from './scope-dialogs';
import { ScopeModal } from './scope-form';
import {
  ConfirmModal, DriftIndicator, EmptyState, errorText, LoadError, MONO, PushStatus,
  useRefreshDhcp, useScopeTemplates, type DhcpCaps,
} from './shared';

export function ScopeDetail({ scopeId, server, caps, onBack }: {
  scopeId: string; server: DhcpServer; caps: DhcpCaps; onBack: () => void;
}) {
  const scope = useQuery({
    queryKey: ['dhcp', 'scope', scopeId],
    queryFn: async () => (await http.get<DhcpScope>(`/ipam/dhcp/scopes/${scopeId}`)).data,
  });
  const templates = useScopeTemplates(caps.templateRead, server.fabric_id);
  const refresh = useRefreshDhcp();
  const [dialog, setDialog] = useState<'edit' | 'push' | 'delete' | 'restore' | null>(null);
  const close = () => setDialog(null);

  if (scope.isLoadingError || isAccessLost(scope.error)) return <LoadError what="the scope" error={scope.error} onRetry={() => scope.refetch()} />;
  const s = scope.data;
  if (!s) return <StatusIndicator type="loading">Loading scope…</StatusIndicator>;
  const deleted = s.deleted_at !== null;
  const template = s.template_id
    ? templates.data?.find((t) => t.id === s.template_id)?.name ?? s.template_id
    : '—';

  return (
    <SpaceBetween size="m">
      {scope.isError && <LoadError what="the scope" error={scope.error} onRetry={() => scope.refetch()} />}
      <Header
        variant="h2"
        description={`${s.prefix} on ${server.name}`}
        actions={
          <SpaceBetween direction="horizontal" size="xs">
            <Button onClick={onBack}>All scopes</Button>
            {!deleted && caps.scopeDelete && <Button onClick={() => setDialog('delete')}>Delete</Button>}
            {!deleted && caps.scopeUpdate && <Button onClick={() => setDialog('edit')}>Edit</Button>}
            {!deleted && caps.scopePush && (
              <Button
                variant="primary" disabled={!s.enabled} disabledReason="Enable the scope to push it."
                onClick={() => setDialog('push')}
              >
                Push to Kea
              </Button>
            )}
            {deleted && caps.scopeDelete && <Button variant="primary" onClick={() => setDialog('restore')}>Restore</Button>}
          </SpaceBetween>
        }
      >
        {s.name}
      </Header>
      {deleted && <Alert type="warning">Deleted {formatDate(s.deleted_at)}. Restore it to make changes.</Alert>}
      <Container>
        <KeyValuePairs
          columns={4}
          items={[
            { label: 'Kea status', value: deleted ? '—' : <DriftIndicator status={driftStatus(s)} /> },
            { label: 'Last checked', value: s.last_diff_at ? formatDate(s.last_diff_at) : 'never' },
            { label: 'Kea subnet ID', value: s.kea_subnet_id ?? '—' },
            { label: 'Scope', value: s.enabled ? 'Enabled' : 'Disabled' },
            { label: 'Template', value: template },
            { label: 'Description', value: s.description ?? '—' },
          ]}
        />
      </Container>
      <Tabs
        tabs={[
          { id: 'config', label: 'Configuration', content: <Configuration scope={s} /> },
          ...(deleted ? [] : [
            { id: 'drift', label: 'Compare with Kea', content: <LiveDiff scopeId={s.id} /> },
          ]),
          { id: 'history', label: 'Push history', content: <PushHistory scopeId={s.id} /> },
          ...(!deleted && caps.reconcile ? [
            { id: 'reconcile', label: 'IPAM check', content: <Reconcile scope={s} canSync={caps.reconcileSync} /> },
          ] : []),
        ]}
      />
      {dialog === 'edit' && (
        <ScopeModal server={server} scope={s} caps={caps} onClose={close} onSaved={async () => { close(); await refresh(); }} />
      )}
      {dialog === 'push' && <PushScopeDialog scope={s} server={server} onClose={close} />}
      {dialog === 'delete' && <DeleteScopeDialog scope={s} server={server} onClose={close} />}
      {dialog === 'restore' && <RestoreScopeDialog scope={s} onClose={close} />}
    </SpaceBetween>
  );
}

function Configuration({ scope: s }: { scope: DhcpScope }) {
  const seconds = (v: number | null) => (v === null ? 'inherited' : `${v} s`);
  return (
    <SpaceBetween size="l">
      <Table
        variant="embedded" header={<Header variant="h3" counter={`(${s.pools.length})`}>Address pools</Header>}
        items={s.pools} empty={<EmptyState>No pools. Only reserved clients get an address.</EmptyState>}
        columnDefinitions={[
          { id: 'first', header: 'First address', cell: (p) => <span style={MONO}>{p.first}</span> },
          { id: 'last', header: 'Last address', cell: (p) => <span style={MONO}>{p.last}</span> },
        ]}
      />
      {s.ip_family === 6 && (
        <Table
          variant="embedded" header={<Header variant="h3" counter={`(${s.pd_pools?.length ?? 0})`}>Prefix delegation pools</Header>}
          items={s.pd_pools ?? []} empty={<EmptyState>No delegation pools.</EmptyState>}
          columnDefinitions={[
            { id: 'prefix', header: 'Prefix', cell: (p) => <span style={MONO}>{p.prefix}</span> },
            { id: 'len', header: 'Delegated length', cell: (p) => `/${p.delegated_len}` },
          ]}
        />
      )}
      <Table<DhcpReservation>
        variant="embedded" header={<Header variant="h3" counter={`(${s.reservations.length})`}>Reservations</Header>}
        items={s.reservations} empty={<EmptyState>No reservations.</EmptyState>}
        columnDefinitions={[
          { id: 'id', header: s.ip_family === 4 ? 'MAC' : 'DUID', cell: (r) => <span style={MONO}>{r.mac ?? r.duid}</span> },
          { id: 'ip', header: 'IP address', cell: (r) => <span style={MONO}>{r.ip}</span> },
          { id: 'host', header: 'Hostname', cell: (r) => r.hostname ?? '—' },
        ]}
      />
      <Table
        variant="embedded"
        header={<Header variant="h3" counter={`(${s.options.length})`} description="Set on this scope. Template options are added when it is pushed.">DHCP options</Header>}
        items={s.options} empty={<EmptyState>No options set on this scope.</EmptyState>}
        columnDefinitions={[
          { id: 'name', header: 'Option', cell: (o) => o.name ?? `Code ${o.code}` },
          { id: 'data', header: 'Value', cell: (o) => <span style={MONO}>{o.data}</span> },
        ]}
      />
      <KeyValuePairs
        columns={4}
        items={[
          { label: 'Valid lifetime', value: seconds(s.valid_lifetime_seconds) },
          { label: 'Renew timer', value: seconds(s.renew_timer_seconds) },
          { label: 'Rebind timer', value: seconds(s.rebind_timer_seconds) },
          ...(s.ip_family === 6 ? [{ label: 'Preferred lifetime', value: seconds(s.preferred_lifetime_seconds) }] : []),
        ]}
      />
    </SpaceBetween>
  );
}

function LiveDiff({ scopeId }: { scopeId: string }) {
  const diff = useScopeDiff(scopeId);
  return (
    <SpaceBetween size="m">
      <Button iconName="refresh" loading={diff.isFetching} onClick={() => diff.refetch()}>Compare again</Button>
      {diff.isError && <Alert type="error" header="Could not compare with Kea">{errorText(diff.error)}</Alert>}
      {diff.data && <DiffView diff={diff.data} />}
    </SpaceBetween>
  );
}

const OPERATION: Record<string, string> = { add: 'Add', update: 'Update', delete: 'Delete' };

function PushHistory({ scopeId }: { scopeId: string }) {
  const history = useQuery({
    queryKey: ['dhcp', 'history', scopeId],
    queryFn: async () => (await http.get<{ entries: PushHistoryEntry[] }>(
      `/ipam/dhcp/scopes/${scopeId}/push-history`, { params: { limit: 100 } },
    )).data.entries,
  });
  if (history.isError) return <LoadError what="the push history" error={history.error} onRetry={() => history.refetch()} />;
  return (
    <Table<PushHistoryEntry>
      variant="embedded" loading={history.isLoading} loadingText="Loading push history…" wrapLines
      items={history.data ?? []} trackBy="id" empty={<EmptyState>Never pushed.</EmptyState>}
      header={<Header variant="h3" description="The latest 100 attempts.">Push history</Header>}
      columnDefinitions={[
        { id: 'at', header: 'When', cell: (h) => formatDate(h.attempted_at), width: 200 },
        { id: 'op', header: 'Change', cell: (h) => OPERATION[h.operation] ?? h.operation, width: 110 },
        { id: 'status', header: 'Result', cell: (h) => <PushStatus status={h.status} />, width: 190 },
        { id: 'error', header: 'Details', cell: (h) => h.error ?? '—' },
        { id: 'ms', header: 'Took', cell: (h) => (h.duration_ms === null ? '—' : `${h.duration_ms} ms`), width: 100 },
      ]}
    />
  );
}

const CHECK: Record<string, { type: StatusIndicatorProps.Type; label: string }> = {
  clean: { type: 'success', label: 'Matches' },
  unbacked: { type: 'pending', label: 'Not in IPAM' },
  collision: { type: 'warning', label: 'Address in use' },
  mac_mismatch: { type: 'error', label: 'Different MAC' },
  duid_mismatch: { type: 'error', label: 'Different DUID' },
};

function Reconcile({ scope, canSync }: { scope: DhcpScope; canSync: boolean }) {
  const refresh = useRefreshDhcp();
  const [confirming, setConfirming] = useState(false);
  const linked = scope.subnet_id !== null;
  const report = useQuery({
    queryKey: ['dhcp', 'reconcile', scope.id],
    queryFn: async () => (await http.get<ReconcileReport>(`/ipam/dhcp/scopes/${scope.id}/reconcile`)).data,
    enabled: linked,
  });
  if (!linked) {
    return <Alert type="info">Link this scope to an IPAM subnet to check its reservations.</Alert>;
  }
  if (report.isLoadingError || isAccessLost(report.error)) return <LoadError what="the IPAM check" error={report.error} onRetry={() => report.refetch()} />;
  const entries = report.data?.entries ?? [];
  const syncable = entries.some(isSyncable);
  return (
    <>
      {report.isError && <LoadError what="the IPAM check" error={report.error} onRetry={() => report.refetch()} />}
      <Table
        variant="embedded" loading={report.isLoading} loadingText="Checking reservations…" wrapLines
        items={entries} empty={<EmptyState>No reservations to check.</EmptyState>}
        header={
          <Header
            variant="h3" counter={`(${entries.length})`}
            description="Compares this scope’s reservations with the addresses recorded in IPAM."
            actions={canSync && (
              <Button
                disabled={!syncable} disabledReason="Every reservation is recorded or needs a manual fix."
                onClick={() => setConfirming(true)}
              >
                Record in IPAM
              </Button>
            )}
          >
            Reservations and IPAM
          </Header>
        }
        columnDefinitions={[
          { id: 'ip', header: 'IP address', cell: (e) => <span style={MONO}>{e.reservation_ip}</span>, isRowHeader: true },
          { id: 'id', header: scope.ip_family === 4 ? 'MAC' : 'DUID', cell: (e) => <span style={MONO}>{e.identifier}</span> },
          {
            id: 'status', header: 'Result',
            cell: (e) => {
              if (isLeaseOnly(e)) return <StatusIndicator type="pending">Leased only</StatusIndicator>;
              return <StatusIndicator type={CHECK[e.status]?.type ?? 'info'}>{CHECK[e.status]?.label ?? e.status}</StatusIndicator>;
            },
          },
          { id: 'note', header: 'Note', cell: (e) => e.note ?? '—' },
        ]}
      />
      {confirming && (
        <ConfirmModal
          title="Record reservations in IPAM?" confirmLabel="Record in IPAM" onClose={() => setConfirming(false)}
          onConfirm={async () => {
            const r = (await http.post<ReconcileSyncReport>(`/ipam/dhcp/scopes/${scope.id}/reconcile/sync`, {})).data;
            const skipped = r.skipped_collision + r.skipped_mac_mismatch + r.skipped_duid_mismatch;
            toast.success(`${r.upserted} added, ${r.promoted} converted from leases, ${skipped} left for you to fix`);
            await refresh();
          }}
        >
          <Box>
            This adds missing reservations to IPAM and marks matching DHCP leases as reservations.
            Addresses someone assigned by hand are not changed. Kea is not affected.
          </Box>
        </ConfirmModal>
      )}
    </>
  );
}
