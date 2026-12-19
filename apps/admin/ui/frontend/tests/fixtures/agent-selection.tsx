import { render } from '@testing-library/react';
import { vi } from 'vitest';
import type { Agent } from '../../src/api/types';
import { AgentsPage } from '../../src/pages/AgentsPage';

export const connection = { id: 'agent-selection-fixture', name: 'Commander', url: 'https://commander.example.test' };
export const credentials = { username: 'operator', url: connection.url };

export function readyAgent(suffix: string, type = 'nuclei-check-agent'): Agent {
  const now = new Date().toISOString();
  return {
    id: `${type}-${suffix.padStart(8, '0')}`, type, version: 'v0.1.0', status: 'ready', stale: false, work: null,
    server: { ip_address: '10.0.0.1', hostname: `host-${suffix}` }, responsibilities: [], actions: [],
    discovery_scope: null, config: {}, last_seen: now, last_heartbeat: now,
  } as Agent;
}

export function stopRequested(agent: Agent): Agent {
  return { ...agent, status: 'stop_requested', stop_command_id: 'a1234567-1234-4123-8123-123456789abc',
    stop_requested_at: new Date().toISOString() } as Agent;
}

export function view() {
  return render(<AgentsPage connection={connection} credentials={credentials} onSignIn={vi.fn()} />);
}
