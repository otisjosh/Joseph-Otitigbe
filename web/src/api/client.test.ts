import { afterEach, describe, expect, it, vi } from 'vitest';
import { ApiClient, ApiError } from './client';

function jsonResponse(body: unknown, status = 200, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  });
}

describe('ApiClient', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('sends the bearer token and parses a record page', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ records: [], next_cursor: null }));
    vi.stubGlobal('fetch', fetchMock);

    const page = await new ApiClient('atlas_secret').listRecords({ limit: 25, order: 'asc' });

    expect(page).toEqual({ records: [], next_cursor: null });
    expect(fetchMock).toHaveBeenCalledWith(
      '/records?limit=25&order=asc',
      expect.objectContaining({
        method: 'GET',
        cache: 'no-store',
        credentials: 'same-origin',
        referrerPolicy: 'no-referrer',
        headers: expect.objectContaining({ Authorization: 'Bearer atlas_secret' }),
      }),
    );
  });

  it('encodes filters and omits empty values', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ records: [], next_cursor: null }));
    vi.stubGlobal('fetch', fetchMock);

    await new ApiClient('atlas_secret').listRecords({
      q: 'Ada Lovelace',
      email: '',
      cursor: 'next/page',
      limit: 10,
    });

    expect(fetchMock.mock.calls[0][0]).toBe('/records?q=Ada+Lovelace&cursor=next%2Fpage&limit=10');
  });

  it('throws a structured ApiError and exposes the request id', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(
      jsonResponse({ error: { code: 'forbidden', message: 'admin role required' } }, 403, { 'X-Request-ID': 'req-42' }),
    ));

    const request = new ApiClient('atlas_secret').listKeys();
    await expect(request).rejects.toMatchObject({
      name: 'ApiError',
      status: 403,
      code: 'forbidden',
      message: 'admin role required',
      requestId: 'req-42',
    });
  });

  it('notifies the caller when a request is unauthorized', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse({ error: { code: 'unauthorized', message: 'invalid key' } }, 401)));
    const onUnauthorized = vi.fn();

    await expect(new ApiClient('atlas_secret', onUnauthorized).listRoles()).rejects.toBeInstanceOf(ApiError);
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });

  it('sends an idempotency key and JSON body when creating a record', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({
      id: 7,
      name: 'Ada Lovelace',
      email: 'ada@example.com',
      created_at: '2026-01-01T12:00:00Z',
      updated_at: '2026-01-01T12:00:00Z',
    }, 201));
    vi.stubGlobal('fetch', fetchMock);

    await new ApiClient('atlas_secret').createRecord(
      { name: 'Ada Lovelace', email: 'ada@example.com' },
      'idem-123',
    );

    expect(fetchMock).toHaveBeenCalledWith(
      '/records',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ name: 'Ada Lovelace', email: 'ada@example.com' }),
        headers: expect.objectContaining({
          Authorization: 'Bearer atlas_secret',
          'Content-Type': 'application/json',
          'Idempotency-Key': 'idem-123',
        }),
      }),
    );
  });

  it('supports no-content delete responses', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(null, { status: 204 })));

    await expect(new ApiClient('atlas_secret').deleteRecord(9)).resolves.toBeUndefined();
  });
});
