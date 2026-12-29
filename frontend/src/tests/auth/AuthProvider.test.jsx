import { StrictMode } from 'react';
import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { authorizedRequest, clearSession } from '../../api/client.js';
import { jsonResponse, mockUser as user } from '../testData.js';
import AuthProvider from '../../auth/AuthProvider.jsx';
import useAuth from '../../auth/useAuth.js';

function SessionState() {
  const auth = useAuth();
  const { status, user: currentUser } = auth;

  return (
    <div>
      <output data-testid="status">{status}</output>
      <output data-testid="has-access">{String('access' in auth)}</output>
      {currentUser && <p>{currentUser.name} — {currentUser.email}</p>}
    </div>
  );
}

function renderProvider() {
  return render(
    <StrictMode>
      <AuthProvider>
        <SessionState />
      </AuthProvider>
    </StrictMode>,
  );
}

afterEach(() => {
  cleanup();
  clearSession();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('AuthProvider', () => {
  it('восстанавливает пользователя и access-токен одним refresh', async () => {
    const fetchMock = vi.fn((url) => {
      if (url === '/api/auth/refresh/') {
        return Promise.resolve(jsonResponse({ access: 'restored-token', user }));
      }
      if (url === '/api/auth/token-check/') {
        return Promise.resolve(jsonResponse({ ok: true }));
      }

      throw new Error(`Неожиданный запрос: ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderProvider();

    expect(screen.getByTestId('status')).toHaveTextContent('loading');
    await waitFor(() => {
      expect(screen.getByTestId('status')).toHaveTextContent('authenticated');
    });
    expect(screen.getByText('Анна — anna@example.ru')).toBeInTheDocument();
    expect(screen.getByTestId('has-access')).toHaveTextContent('false');
    expect(screen.queryByText('restored-token')).not.toBeInTheDocument();
    expect(fetchMock.mock.calls.filter(([url]) => url === '/api/auth/refresh/')).toHaveLength(1);
    expect(fetchMock).not.toHaveBeenCalledWith('/api/auth/me/', expect.anything());

    await authorizedRequest('/token-check/');
    expect(fetchMock).toHaveBeenLastCalledWith('/api/auth/token-check/', expect.objectContaining({
      headers: expect.objectContaining({ Authorization: 'Bearer restored-token' }),
    }));
  });

  it.each([401, 403])('завершает загрузку анонимной сессией при %s', async status => {
    const fetchMock = vi.fn(async () => jsonResponse({}, status));
    vi.stubGlobal('fetch', fetchMock);

    renderProvider();

    await waitFor(() => {
      expect(screen.getByTestId('status')).toHaveTextContent('anonymous');
    });
    expect(screen.queryByText(/anna@example\.ru/)).not.toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it.each([
    ['сетевой ошибке', () => Promise.reject(new TypeError('Failed to fetch'))],
    ['503', async () => jsonResponse({}, 503)],
    ['неполной сессии', async () => jsonResponse({ access: 'token', user: {} })],
  ])('при %s предлагает повторить проверку сессии', async (_, fail) => {
    const fetchMock = vi.fn().mockImplementationOnce(fail)
      .mockResolvedValueOnce(jsonResponse({ access: 'new-token', user }));
    vi.stubGlobal('fetch', fetchMock);
    renderProvider();
    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось проверить сессию');
    expect(screen.getByTestId('status')).toHaveTextContent('unavailable');
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await userEvent.click(screen.getByRole('button', { name: 'Повторить' }));
    expect(await screen.findByText(/anna@example\.ru/)).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it('сохраняет пользователя при сбое обновления и использует новый токен после повтора', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ access: 'old', user }))
      .mockResolvedValueOnce(jsonResponse({}, 401))
      .mockResolvedValueOnce(jsonResponse({}, 503))
      .mockResolvedValueOnce(jsonResponse({ access: 'new', user }))
      .mockResolvedValueOnce(jsonResponse({ ok: true }));
    vi.stubGlobal('fetch', fetchMock);
    renderProvider();
    await screen.findByText(/anna@example\.ru/);
    await act(async () => {
      await expect(authorizedRequest('/me/')).rejects.toMatchObject({ status: 503 });
    });
    expect(screen.getByTestId('status')).toHaveTextContent('authenticated');
    expect(screen.getByText(/anna@example\.ru/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Повторить' }));
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    await authorizedRequest('/me/');
    expect(fetchMock.mock.lastCall[1].headers.Authorization).toBe('Bearer new');
  });
});
