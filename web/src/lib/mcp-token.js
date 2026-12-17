const endpoint = '/api/account/mcp-token';

async function request(method) {
  const headers = method === 'POST' ? { 'Content-Type': 'application/json' } : undefined;
  const response = await fetch(endpoint, { method, headers, cache: 'no-store' });
  if (!response.ok) throw new Error(String(response.status));
  if (response.status !== 204) return response.json();
}

export const readMCPToken = () => request('GET');
export const createMCPToken = () => request('POST');
export const revokeMCPToken = () => request('DELETE');
