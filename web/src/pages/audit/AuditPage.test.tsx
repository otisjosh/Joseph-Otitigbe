import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ApiClient } from '../../api/client';
import type { AuditEvent } from '../../api/types';
import { renderWithProviders } from '../../test/render';
import { AuditPage } from './AuditPage';

const event: AuditEvent = {
  id: 12,
  occurred_at: '2026-01-01T12:00:00Z',
  action: 'record.created',
  resource_type: 'record',
  resource_id: 7,
  actor_key_id: 2,
  details: { name: 'Ada Lovelace' },
  request_id: '0123456789abcdef0123456789abcdef',
};

function jsonResponse(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('AuditPage', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('renders audit events and opens the safe details view', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.startsWith('/audit-logs')) {
        return jsonResponse({ events: [event] });
      }
      return jsonResponse({ error: { code: 'not_found', message: 'unexpected request' } });
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    renderWithProviders(<AuditPage />, new ApiClient('atlas_test_key'));

    expect(await screen.findByText('record.created')).toBeInTheDocument();
    expect(screen.getByText('record #7')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'View' }));

    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent('Audit event #12');
    expect(dialog).toHaveTextContent('0123456789abcdef0123456789abcdef');
    expect(dialog).toHaveTextContent('Ada Lovelace');
  });

  it('sends filter parameters to the audit endpoint', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      void input;
      return jsonResponse({ events: [] });
    });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    renderWithProviders(<AuditPage />, new ApiClient('atlas_test_key'));

    await screen.findByText('No audit events match');
    await user.type(screen.getByLabelText('Action'), 'record.deleted');
    await user.selectOptions(screen.getByLabelText('Resource'), 'record');

    expect(await screen.findByText('No audit events match')).toBeInTheDocument();
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([input]) => String(input).includes('action=record.deleted'))).toBe(true);
    });
    expect(fetchMock.mock.calls.some(([input]) => String(input).includes('resource_type=record'))).toBe(true);
  });
});
