// Pushing changes a live DHCP server, so both dialogs compare DCIM with Kea
// first and show what would change before the confirm button is usable.
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';

import Alert from '@cloudscape-design/components/alert';
import Box from '@cloudscape-design/components/box';
import Button from '@cloudscape-design/components/button';
import Modal from '@cloudscape-design/components/modal';
import SpaceBetween from '@cloudscape-design/components/space-between';
import StatusIndicator from '@cloudscape-design/components/status-indicator';
import Table from '@cloudscape-design/components/table';

import { http } from '@/lib/http';
import {
  describeKeaValue,
  type BulkResult, type DhcpScope, type DhcpServer, type DiffResult, type PushResult,
} from '@/lib/dhcp';
import { DriftIndicator, errorText, MONO, PushStatus, useRefreshDhcp } from './shared';

/** Live comparison. Never refetched on its own: each run calls Kea. */
const LIVE = { gcTime: 0, retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false } as const;

export function useScopeDiff(scopeId: string) {
  const refresh = useRefreshDhcp();
  return useQuery({
    queryKey: ['dhcp-kea', 'diff', scopeId],
    queryFn: async () => {
      const r = await http.get<DiffResult>(`/ipam/dhcp/scopes/${scopeId}/diff`);
      void refresh(); // the call also stored a new drift status
      return r.data;
    },
    ...LIVE,
  });
}

export function DiffView({ diff }: { diff: DiffResult }) {
  const rows = Object.entries(diff.delta).map(([field, v]) => ({ field, ...v }));
  return (
    <SpaceBetween size="s">
      <DriftIndicator status={diff.status} />
      {diff.status === 'never_pushed' && <Box>Kea does not have this scope yet.</Box>}
      {diff.status === 'missing_from_kea' && (
        <Box>DCIM pushed this scope as Kea subnet {diff.kea_subnet_id}, but Kea no longer has it.</Box>
      )}
      {diff.status === 'in_sync' && <Box>Kea matches DCIM.</Box>}
      {diff.error && <Alert type="error" header="Kea could not be compared">{diff.error}</Alert>}
      {rows.length > 0 && (
        <Table
          variant="embedded"
          items={rows}
          trackBy="field"
          wrapLines
          columnDefinitions={[
            { id: 'field', header: 'Field', cell: (r) => <span style={MONO}>{r.field}</span>, isRowHeader: true, width: 160 },
            { id: 'kea', header: 'Kea now', cell: (r) => <ValueLines value={r.kea} /> },
            { id: 'dcim', header: 'DCIM', cell: (r) => <ValueLines value={r.dcim} /> },
          ]}
        />
      )}
    </SpaceBetween>
  );
}

function ValueLines({ value }: { value: unknown }) {
  return <div style={{ ...MONO, whiteSpace: 'pre-wrap' }}>{describeKeaValue(value).join('\n')}</div>;
}

function Footer({ done, busy, disabled, label, onPush, onClose }: {
  done: boolean; busy: boolean; disabled: boolean; label: string;
  onPush: () => void; onClose: () => void;
}) {
  return (
    <Box float="right">
      <SpaceBetween direction="horizontal" size="xs">
        <Button variant={done ? 'primary' : 'link'} onClick={onClose} disabled={busy}>{done ? 'Close' : 'Cancel'}</Button>
        {!done && <Button variant="primary" onClick={onPush} loading={busy} disabled={disabled}>{label}</Button>}
      </SpaceBetween>
    </Box>
  );
}

export function PushScopeDialog({ scope, server, onClose }: {
  scope: DhcpScope; server: DhcpServer; onClose: () => void;
}) {
  const diff = useScopeDiff(scope.id);
  const refresh = useRefreshDhcp();
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<PushResult | null>(null);
  const [failure, setFailure] = useState<string | null>(null);

  async function push() {
    setBusy(true);
    setFailure(null);
    try {
      setResult((await http.post<PushResult>(`/ipam/dhcp/scopes/${scope.id}/push`, {})).data);
    } catch (err) {
      setFailure(errorText(err));
    } finally {
      setBusy(false);
      await refresh();
    }
  }

  return (
    <Modal
      visible size="large" header={`Push ${scope.name} to Kea`}
      onDismiss={() => { if (!busy) onClose(); }}
      footer={
        <Footer
          done={!!result} busy={busy} disabled={diff.isFetching || !server.enabled}
          label="Push to Kea" onPush={push} onClose={onClose}
        />
      }
    >
      <SpaceBetween size="m">
        {!result && (
          <>
            <Box>
              This changes the live configuration of <b>{server.name}</b> for {scope.prefix}.
            </Box>
            {!server.enabled && <Alert type="warning">This server is disabled, so DCIM will not push to it.</Alert>}
            {diff.isFetching && <StatusIndicator type="loading">Comparing with Kea…</StatusIndicator>}
            {diff.isError && <Alert type="error" header="Could not compare with Kea">{errorText(diff.error)}</Alert>}
            {diff.data && !diff.isFetching && <DiffView diff={diff.data} />}
          </>
        )}
        {result?.status === 'ok' && (
          <Alert type="success">Kea accepted the scope as subnet {result.kea_subnet_id}.</Alert>
        )}
        {result && result.status !== 'ok' && (
          <Alert type="error" header="Kea did not accept the scope">{result.error ?? 'No reason given.'}</Alert>
        )}
        {failure && <Alert type="error" header="Push failed">{failure}</Alert>}
      </SpaceBetween>
    </Modal>
  );
}

export type BulkPushKind = 'drifted' | 'all';

export function BulkPushDialog({ server, scopes, kind, onClose }: {
  server: DhcpServer; scopes: DhcpScope[]; kind: BulkPushKind; onClose: () => void;
}) {
  const refresh = useRefreshDhcp();
  const [busy, setBusy] = useState(false);
  const [report, setReport] = useState<BulkResult<PushResult> | null>(null);
  const [failure, setFailure] = useState<string | null>(null);
  const diff = useQuery({
    queryKey: ['dhcp-kea', 'diff-all', server.id],
    queryFn: async () => {
      const r = await http.get<BulkResult<DiffResult>>(`/ipam/dhcp/servers/${server.id}/scopes/diff-all`);
      void refresh();
      return r.data;
    },
    ...LIVE,
  });

  const byId = new Map(scopes.map((s) => [s.id, s]));
  // Same selection the API makes: enabled scopes, and for "drifted" only
  // those whose check just came back drifted.
  const targets = (diff.data?.results ?? []).filter((r) =>
    byId.get(r.scope_id)?.enabled !== false && (kind === 'all' || r.status === 'drifted'));

  async function push() {
    setBusy(true);
    setFailure(null);
    try {
      const path = kind === 'all' ? 'push-all' : 'push-drifted';
      setReport((await http.post<BulkResult<PushResult>>(`/ipam/dhcp/servers/${server.id}/scopes/${path}`, {})).data);
    } catch (err) {
      setFailure(errorText(err));
    } finally {
      setBusy(false);
      await refresh();
    }
  }

  const scopeName = (r: { scope_id: string }) => {
    const s = byId.get(r.scope_id);
    return s ? `${s.name} (${s.prefix})` : r.scope_id;
  };
  const failed = report ? report.results.filter((r) => r.status !== 'ok').length : 0;
  const count = `${targets.length} ${targets.length === 1 ? 'scope' : 'scopes'}`;

  return (
    <Modal
      visible size="large"
      header={kind === 'all' ? `Push all scopes to ${server.name}` : `Push drifted scopes to ${server.name}`}
      onDismiss={() => { if (!busy) onClose(); }}
      footer={
        <Footer
          done={!!report} busy={busy}
          disabled={!diff.data || targets.length === 0 || !server.enabled}
          label={diff.data ? `Push ${count}` : 'Push'} onPush={push} onClose={onClose}
        />
      }
    >
      <SpaceBetween size="m">
        {!report && (
          <>
            {!server.enabled && <Alert type="warning">This server is disabled, so DCIM will not push to it.</Alert>}
            {diff.isLoading && <StatusIndicator type="loading">Comparing every scope with Kea…</StatusIndicator>}
            {diff.isError && <Alert type="error" header="Could not compare with Kea">{errorText(diff.error)}</Alert>}
            {diff.data && targets.length === 0 && (
              <Box>{kind === 'all' ? 'This server has no enabled scopes.' : 'No enabled scope has drifted. Nothing to push.'}</Box>
            )}
            {targets.length > 0 && (
              <>
                <Box>This changes the live configuration of <b>{server.name}</b> for {count}, one at a time.</Box>
                <Table<DiffResult>
                  variant="embedded" items={targets} trackBy="scope_id"
                  columnDefinitions={[
                    { id: 'scope', header: 'Scope', isRowHeader: true, cell: scopeName },
                    { id: 'status', header: 'Now', cell: (r) => <DriftIndicator status={r.status} /> },
                    { id: 'fields', header: 'Fields that differ', cell: (r) => Object.keys(r.delta).join(', ') || '—' },
                  ]}
                />
              </>
            )}
          </>
        )}
        {report && (
          <>
            {failed === 0
              ? <Alert type="success">{`Kea accepted ${report.total} of ${report.total}.`}</Alert>
              : <Alert type="error">{`Kea did not accept ${failed} of ${report.total}.`}</Alert>}
            <Table<PushResult>
              variant="embedded" items={report.results} trackBy="scope_id" wrapLines
              columnDefinitions={[
                { id: 'scope', header: 'Scope', isRowHeader: true, cell: scopeName },
                { id: 'status', header: 'Result', cell: (r) => <PushStatus status={r.status} /> },
                { id: 'error', header: 'Reason', cell: (r) => r.error ?? '—' },
              ]}
            />
          </>
        )}
        {failure && <Alert type="error" header="Push failed">{failure}</Alert>}
      </SpaceBetween>
    </Modal>
  );
}
