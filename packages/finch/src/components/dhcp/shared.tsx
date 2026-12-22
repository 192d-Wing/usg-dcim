import { useState, type ReactNode } from 'react';
import { useGetIdentity } from '@refinedev/core';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { toast } from 'sonner';

import Alert from '@cloudscape-design/components/alert';
import Box from '@cloudscape-design/components/box';
import Button from '@cloudscape-design/components/button';
import Modal from '@cloudscape-design/components/modal';
import SpaceBetween from '@cloudscape-design/components/space-between';
import StatusIndicator, { type StatusIndicatorProps } from '@cloudscape-design/components/status-indicator';

import { hasCap } from '@/lib/caps';
import { http } from '@/lib/http';
import type { DhcpScopeTemplate, DhcpServer, DriftSummary } from '@/lib/dhcp';

export type Fabric = { id: string; name: string };

export const MONO: React.CSSProperties = { fontFamily: 'ui-monospace, monospace', fontSize: 12 };

export const errorText = (err: unknown) => (err instanceof Error ? err.message : 'failed');

/** Every row of a paged list endpoint (500 is the API's page limit). */
export async function fetchAll<T>(path: string, params: Record<string, string> = {}): Promise<T[]> {
  const out: T[] = [];
  for (;;) {
    const r = await http.get<{ items: T[]; total: number }>(path, {
      params: { ...params, limit: 500, offset: out.length },
    });
    out.push(...r.data.items);
    if (r.data.items.length === 0 || out.length >= r.data.total) return out;
  }
}

export function useDhcpCaps() {
  const { data: identity } = useGetIdentity<{ capabilities: string[] }>();
  const can = (code: string) => hasCap(identity?.capabilities, `ipam:${code}`);
  return {
    serverCreate: can('dhcp-servers:create'),
    serverUpdate: can('dhcp-servers:update'),
    serverDelete: can('dhcp-servers:delete'),
    scopeRead: can('dhcp-scopes:read'),
    scopeCreate: can('dhcp-scopes:create'),
    scopeUpdate: can('dhcp-scopes:update'),
    scopeDelete: can('dhcp-scopes:delete'),
    scopePush: can('dhcp-scopes:push'),
    reconcile: can('dhcp-scopes:reconcile'),
    reconcileSync: can('dhcp-scopes:reconcile-sync'),
    templateRead: can('dhcp-scope-templates:read'),
    templateCreate: can('dhcp-scope-templates:create'),
    templateUpdate: can('dhcp-scope-templates:update'),
    templateDelete: can('dhcp-scope-templates:delete'),
  };
}
export type DhcpCaps = ReturnType<typeof useDhcpCaps>;

// Everything under the 'dhcp' key comes from DCIM's own database and is safe
// to refetch at will. Calls that reach a Kea server use the 'dhcp-kea' key,
// so refreshing the tables never causes a round of requests to Kea.
export function useRefreshDhcp() {
  const qc = useQueryClient();
  return () => qc.invalidateQueries({ queryKey: ['dhcp'] });
}

export const useDhcpServers = () => useQuery({
  queryKey: ['dhcp', 'servers'],
  queryFn: () => fetchAll<DhcpServer>('/ipam/dhcp/servers'),
});

export const useDriftSummary = (enabled: boolean) => useQuery({
  queryKey: ['dhcp', 'summary'],
  queryFn: async () => (await http.get<DriftSummary>('/ipam/dhcp/drift-summary')).data,
  enabled,
});

export const useScopeTemplates = (enabled: boolean, fabricId?: string) => useQuery({
  queryKey: ['dhcp', 'templates', fabricId ?? 'all'],
  queryFn: () => fetchAll<DhcpScopeTemplate>(
    '/ipam/dhcp/scope-templates', fabricId ? { fabric_id: fabricId } : {},
  ),
  enabled,
});

const DRIFT: Record<string, { type: StatusIndicatorProps.Type; label: string }> = {
  in_sync: { type: 'success', label: 'In sync' },
  drifted: { type: 'warning', label: 'Drifted' },
  missing_from_kea: { type: 'error', label: 'Missing from Kea' },
  never_pushed: { type: 'pending', label: 'Not pushed' },
  error: { type: 'error', label: 'Check failed' },
};
export const driftLabel = (s: string) => DRIFT[s]?.label ?? s;

export function DriftIndicator({ status }: { status: string | null }) {
  const d = status ? DRIFT[status] : undefined;
  if (!d) return <StatusIndicator type="pending">Not checked</StatusIndicator>;
  return <StatusIndicator type={d.type}>{d.label}</StatusIndicator>;
}

export function PushStatus({ status }: { status: string }) {
  if (status === 'ok') return <StatusIndicator type="success">OK</StatusIndicator>;
  if (status === 'unsupported') return <StatusIndicator type="warning">Not supported by Kea</StatusIndicator>;
  return <StatusIndicator type="error">Failed</StatusIndicator>;
}

export function LoadError({ what, error, onRetry }: { what: string; error: unknown; onRetry: () => void }) {
  return (
    <Alert type="error" header={`Could not load ${what}`} action={<Button onClick={onRetry}>Retry</Button>}>
      {errorText(error)}
    </Alert>
  );
}

export function EmptyState({ children }: { children: ReactNode }) {
  return <Box textAlign="center" color="inherit" padding="m">{children}</Box>;
}

/** Confirmation for one action. Stays open, showing the error, on failure. */
export function ConfirmModal({ title, confirmLabel, children, onConfirm, onClose }: {
  title: string; confirmLabel: string; children: ReactNode;
  onConfirm: () => Promise<void>; onClose: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  async function run() {
    setBusy(true);
    setError(null);
    try {
      await onConfirm();
      onClose();
    } catch (err) {
      setError(errorText(err));
      setBusy(false);
    }
  }
  return (
    <Modal
      visible
      header={title}
      onDismiss={() => { if (!busy) onClose(); }}
      footer={
        <Box float="right">
          <SpaceBetween direction="horizontal" size="xs">
            <Button variant="link" onClick={onClose} disabled={busy}>Cancel</Button>
            <Button variant="primary" onClick={run} loading={busy}>{confirmLabel}</Button>
          </SpaceBetween>
        </Box>
      }
    >
      <SpaceBetween size="m">
        {children}
        {error && <Alert type="error">{error}</Alert>}
      </SpaceBetween>
    </Modal>
  );
}

/** Refresh one scope's stored drift status after a change. DCIM does not
 *  do this itself, so the tables would keep showing the old status. A failed
 *  check is recorded by the API as a status, so only log-worthy errors toast. */
export async function recheckDrift(scopeId: string) {
  try {
    await http.get(`/ipam/dhcp/scopes/${scopeId}/diff`);
  } catch (err) {
    toast.warning(`Could not refresh the drift status: ${errorText(err)}`);
  }
}
