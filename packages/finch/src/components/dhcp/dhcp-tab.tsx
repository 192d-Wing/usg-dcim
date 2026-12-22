// DHCP tab of the IPAM page: servers -> scopes -> one scope, plus templates.
import { useState } from 'react';
import Tabs from '@cloudscape-design/components/tabs';

import { useFabricScope } from '@/contexts/fabric-scope';
import { ScopesPanel } from './scopes-panel';
import { ServersPanel } from './servers-panel';
import { TemplatesPanel } from './templates-panel';
import { useDhcpCaps, useDhcpServers } from './shared';

export function DhcpTab() {
  const caps = useDhcpCaps();
  const { fabrics, fabricId } = useFabricScope();
  const [serverId, setServerId] = useState<string | null>(null);
  const [tab, setTab] = useState('servers');
  const servers = useDhcpServers();
  const server = servers.data?.find((s) => s.id === serverId);

  if (server) return <ScopesPanel server={server} caps={caps} onBack={() => setServerId(null)} />;
  const serversPanel = <ServersPanel caps={caps} fabrics={fabrics} onOpen={setServerId} />;
  if (!caps.templateRead) return serversPanel;
  return (
    <Tabs
      activeTabId={tab}
      onChange={({ detail }) => setTab(detail.activeTabId)}
      tabs={[
        { id: 'servers', label: 'Servers', content: serversPanel },
        {
          id: 'templates', label: 'Scope templates',
          content: <TemplatesPanel caps={caps} fabrics={fabrics} defaultFabricId={fabricId} />,
        },
      ]}
    />
  );
}
