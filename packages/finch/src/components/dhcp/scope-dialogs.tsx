// Delete and restore confirmations for one scope.
import { toast } from 'sonner';
import Alert from '@cloudscape-design/components/alert';
import Box from '@cloudscape-design/components/box';

import { http } from '@/lib/http';
import { deleteReachedKea, type DhcpScope, type DhcpServer, type PushHistoryEntry } from '@/lib/dhcp';
import { ConfirmModal, recheckDrift, useRefreshDhcp } from './shared';

export function DeleteScopeDialog({ scope, server, onClose }: {
  scope: DhcpScope; server: DhcpServer; onClose: () => void;
}) {
  const refresh = useRefreshDhcp();
  const pushed = scope.kea_subnet_id !== null;

  async function remove() {
    await http.delete(`/ipam/dhcp/scopes/${scope.id}`);
    if (pushed) await reportKeaOutcome();
    else toast.success('Scope deleted');
    await refresh();
  }

  async function reportKeaOutcome() {
    try {
      const r = await http.get<{ entries: PushHistoryEntry[] }>(
        `/ipam/dhcp/scopes/${scope.id}/push-history`, { params: { limit: 1 } },
      );
      const outcome = deleteReachedKea(r.data.entries);
      if (outcome.ok) { toast.success('Scope deleted from DCIM and Kea'); return; }
      toast.error(
        `Deleted in DCIM, but Kea may still serve ${scope.prefix}: ${outcome.error ?? 'Kea was not contacted'}`,
        { duration: 20_000 },
      );
    } catch {
      toast.warning(`Deleted in DCIM. Could not confirm that Kea dropped ${scope.prefix}.`, { duration: 20_000 });
    }
  }

  return (
    <ConfirmModal title={`Delete scope ${scope.name}?`} confirmLabel="Delete scope" onConfirm={remove} onClose={onClose}>
      {pushed ? (
        <Alert type="warning">
          This removes {scope.prefix} from the live server <b>{server.name}</b> right away.
          Clients there can no longer get or renew leases.
        </Alert>
      ) : <Box>{scope.prefix} was never pushed, so Kea is not affected.</Box>}
      <Box>You can restore the scope in DCIM later from “Show deleted”.</Box>
    </ConfirmModal>
  );
}

export function RestoreScopeDialog({ scope, onClose }: { scope: DhcpScope; onClose: () => void }) {
  const refresh = useRefreshDhcp();
  return (
    <ConfirmModal
      title={`Restore scope ${scope.name}?`} confirmLabel="Restore scope" onClose={onClose}
      onConfirm={async () => {
        await http.post(`/ipam/dhcp/scopes/${scope.id}/restore`, {});
        if (scope.kea_subnet_id !== null) await recheckDrift(scope.id);
        toast.success('Scope restored in DCIM. Push it to put it back in Kea.');
        await refresh();
      }}
    >
      <Box>This brings {scope.prefix} back in DCIM. Kea does not serve it until you push it.</Box>
    </ConfirmModal>
  );
}
