// LIR is an app of its own (packages/wren), served at /lir/. finch sees a
// path below /lir only when nothing in front of it passes that path on.

import { useEffect } from 'react';
import { useLocation } from 'react-router';
import Alert from '@cloudscape-design/components/alert';
import Box from '@cloudscape-design/components/box';
import Button from '@cloudscape-design/components/button';
import ContentLayout from '@cloudscape-design/components/content-layout';
import Header from '@cloudscape-design/components/header';
import SpaceBetween from '@cloudscape-design/components/space-between';

import { getBridge, isEmbedded } from '@/lib/embedded';

export function LirMovedPage() {
  const { pathname } = useLocation();
  const embedded = isEmbedded();
  // Only the bare path, reached by an in-app link, may load the app. At
  // /lir/ finch itself has answered, so another load would repeat forever.
  const load = !embedded && pathname === '/lir';
  useEffect(() => {
    if (load) globalThis.location.replace('/lir/');
  }, [load]);

  if (load) return null;
  return (
    <ContentLayout header={<Header variant="h1">LIR</Header>}>
      {embedded ? (
        <div data-testid="lir-moved">
          <SpaceBetween size="m">
            <Box variant="p">
              LIR has its own entry in the console. If the button does nothing,
              ask your administrator to add LIR to the console.
            </Box>
            <Button onClick={() => getBridge()?.navigateConsole('lir', '/')}>Open LIR</Button>
          </SpaceBetween>
        </div>
      ) : (
        <div data-testid="lir-unavailable">
          <Alert type="warning" header="LIR is not available">
            The LIR app is not available at this address. Ask your administrator
            to route /lir to it.
          </Alert>
        </div>
      )}
    </ContentLayout>
  );
}
