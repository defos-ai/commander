import { vi } from 'vitest';
import type { Agent } from '../../src/api/types';
import { upstreamURL } from './proxy';

// Serves a fixed agent list and records stop submissions with one canned reply.
export function agentStopAPI(agents: Agent[], reply: { status: number; body: unknown }) {
  const fetch = vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const url = new URL(upstreamURL(input));
    if (url.pathname === '/api/v1/agents/stop' && init.method === 'POST') return Response.json(reply.body, { status: reply.status });
    if (url.pathname === '/api/v1/agents') return Response.json({ items: structuredClone(agents) });
    return Response.json({ error: 'not_found' }, { status: 404 });
  });
  vi.stubGlobal('fetch', fetch);
  return {
    submissions: () => fetch.mock.calls.filter(([, init]) => init?.method === 'POST').map(([, init]) => JSON.parse(init!.body as string)),
  };
}
