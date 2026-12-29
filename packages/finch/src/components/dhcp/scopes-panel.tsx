// Scopes of one DHCP server, with the server-wide check and push actions.
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { toast } from 'sonner';

import Alert from '@cloudscape-design/components/alert';
import Button from '@cloudscape-design/components/button';
import Header from '@cloudscape-design/components/header';
import Link from '@cloudscape-design/components/link';
import Pagination from '@cloudscape-design/components/pagination';
import Select, { type SelectProps } from '@cloudscape-design/components/select';
import SpaceBetween from '@cloudscape-design/components/space-between';
import StatusIndicator from '@cloudscape-design/components/status-indicator';
import Table from '@cloudscape-design/components/table';
import TextFilter from '@cloudscape-design/components/text-filter';
import Toggle from '@cloudscape-design/components/toggle';

import { http, isAccessLost } from '@/lib/http';
import { driftStatus, type BulkResult, type DhcpScope, type DhcpServer, type DiffResult } from '@/lib/dhcp';
import { BulkPushDialog, type BulkPushKind } from './push-dialogs';
import { ScopeDetail } from './scope-detail';
import { ScopeModal } from './scope-form';
import {
  DriftIndicator, driftLabel, EmptyState, errorText, fetchAll, LoadError, MONO,
  useRefreshDhcp, type DhcpCaps,
} from './shared';

const PAGE_SIZE = 50;
const ANY: SelectProps.Option = { value: '', label: 'Any status' };
const STATUS_OPTIONS: SelectProps.Option[] = [
  ANY, ...['in_sync', 'drifted', 'missing_from_kea', 'never_pushed', 'error']
    .map((value) => ({ value, label: driftLabel(value) })),
];

export function ScopesPanel({ server, caps, onBack }: {
  server: DhcpServer; caps: DhcpCaps; onBack: () => void;
}) {
  const refresh = useRefreshDhcp();
  const [scopeId, setScopeId] = useState<string | null>(null);
  const [showDeleted, setShowDeleted] = useState(false);
  const [text, setText] = useState('');
  const [status, setStatus] = useState<SelectProps.Option>(ANY);
  const [page, setPage] = useState(1);
  const [adding, setAdding] = useState(false);
  const [bulk, setBulk] = useState<BulkPushKind | null>(null);
  const [checking, setChecking] = useState(false);

  const scopes = useQuery({
    queryKey: ['dhcp', 'scopes', server.id, showDeleted],
    queryFn: () => fetchAll<DhcpScope>(
      `/ipam/dhcp/servers/${server.id}/scopes`, { include_deleted: String(showDeleted) },
    ),
  });

  if (scopeId) {
    return <ScopeDetail scopeId={scopeId} server={server} caps={caps} onBack={() => setScopeId(null)} />;
  }
  if (scopes.isLoadingError || isAccessLost(scopes.error)) return <LoadError what="scopes" error={scopes.error} onRetry={() => scopes.refetch()} />;

  const all = scopes.data ?? [];
  const live = all.filter((s) => s.deleted_at === null);
  const needle = text.trim().toLowerCase();
  const shown = all.filter((s) =>
    (!needle || `${s.name} ${s.prefix} ${s.description ?? ''}`.toLowerCase().includes(needle))
    && (!status.value || (s.deleted_at === null && driftStatus(s) === status.value)));
  const pages = Math.max(1, Math.ceil(shown.length / PAGE_SIZE));
  const current = Math.min(page, pages);

  async function checkAll() {
    setChecking(true);
    try {
      const { counts, total } = (await http.get<BulkResult<DiffResult>>(
        `/ipam/dhcp/servers/${server.id}/scopes/diff-all`,
      )).data;
      const parts = Object.entries(counts).filter(([, n]) => n > 0)
        .map(([k, n]) => `${n} ${driftLabel(k).toLowerCase()}`);
      const message = `Checked ${total}: ${parts.join(', ') || 'no scopes'}`;
      if (counts.error) toast.error(message);
      else toast.success(message);
    } catch (err) {
      toast.error(errorText(err));
    } finally {
      setChecking(false);
      await refresh();
    }
  }

  return (
    <SpaceBetween size="m">
      {scopes.isError && <LoadError what="scopes" error={scopes.error} onRetry={() => scopes.refetch()} />}
      {!server.enabled && <Alert type="warning">This server is disabled. DCIM will not push to it.</Alert>}
      <Table<DhcpScope>
        variant="container"
        loading={scopes.isLoading}
        loadingText="Loading scopes…"
        items={shown.slice((current - 1) * PAGE_SIZE, current * PAGE_SIZE)}
        trackBy="id"
        header={
          <Header
            counter={`(${all.length})`}
            description={server.kea_url}
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button onClick={onBack}>All servers</Button>
                <Button loading={checking} disabled={live.length === 0} onClick={checkAll}>Check drift</Button>
                {caps.scopePush && (
                  <Button disabled={live.length === 0} onClick={() => setBulk('drifted')}>Push drifted</Button>
                )}
                {caps.scopePush && (
                  <Button disabled={live.length === 0} onClick={() => setBulk('all')}>Push all</Button>
                )}
                {caps.scopeCreate && (
                  <Button variant="primary" iconName="add-plus" onClick={() => setAdding(true)}>Add scope</Button>
                )}
              </SpaceBetween>
            }
          >
            Scopes on {server.name}
          </Header>
        }
        filter={
          <SpaceBetween direction="horizontal" size="s" alignItems="center">
            <TextFilter
              filteringText={text} filteringPlaceholder="Find by name or prefix" filteringAriaLabel="Find scopes"
              onChange={({ detail }) => { setText(detail.filteringText); setPage(1); }}
            />
            <Select
              ariaLabel="Kea status" options={STATUS_OPTIONS} selectedOption={status}
              onChange={({ detail }) => { setStatus(detail.selectedOption); setPage(1); }}
            />
            <Toggle checked={showDeleted} onChange={({ detail }) => setShowDeleted(detail.checked)}>Show deleted</Toggle>
          </SpaceBetween>
        }
        pagination={pages > 1 && (
          <Pagination currentPageIndex={current} pagesCount={pages} onChange={({ detail }) => setPage(detail.currentPageIndex)} />
        )}
        columnDefinitions={[
          {
            id: 'name', header: 'Name', isRowHeader: true,
            cell: (s) => <Link onFollow={(e) => { e.preventDefault(); setScopeId(s.id); }}>{s.name}</Link>,
          },
          { id: 'prefix', header: 'Prefix', cell: (s) => <span style={MONO}>{s.prefix}</span> },
          { id: 'pools', header: 'Pools', cell: (s) => s.pools.length, width: 90 },
          { id: 'reservations', header: 'Reservations', cell: (s) => s.reservations.length, width: 130 },
          {
            id: 'state', header: 'Scope', width: 130,
            cell: (s) => {
              if (s.deleted_at) return <StatusIndicator type="stopped">Deleted</StatusIndicator>;
              return s.enabled ? 'Enabled' : <StatusIndicator type="stopped">Disabled</StatusIndicator>;
            },
          },
          {
            id: 'drift', header: 'Kea status', width: 180,
            cell: (s) => (s.deleted_at ? '—' : <DriftIndicator status={driftStatus(s)} />),
          },
        ]}
        empty={<EmptyState>{all.length === 0 ? 'No scopes on this server.' : 'No scopes match the filter.'}</EmptyState>}
      />
      {adding && (
        <ScopeModal
          server={server} caps={caps} onClose={() => setAdding(false)}
          onSaved={async (saved) => { setAdding(false); await refresh(); setScopeId(saved.id); }}
        />
      )}
      {bulk && <BulkPushDialog server={server} scopes={live} kind={bulk} onClose={() => setBulk(null)} />}
    </SpaceBetween>
  );
}
