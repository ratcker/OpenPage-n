import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  authorizedBlobRequest,
  authorizedRequest,
  clearSession,
  refreshSession,
  request,
  saveSession,
  subscribeToSession,
} from '../../api/client.js';
import { deferred, jsonResponse, mockUser as user } from '../testData.js';

afterEach(() => {
  clearSession();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('Диагностика API', () => {
  it('связывает ошибку сервера с запросом без адреса, заголовков и тела ответа', async () => {
    const log = vi.spyOn(console, 'error').mockImplementation(() => {});
    const id = '0f52ffa3-120d-421c-a307-2af2304c2819';
    const response = jsonResponse({ detail: 'Закрытые данные' }, 503);
    response.headers.set('X-Request-ID', id);
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response));
    saveSession({ access: 'private-token', user });

    await expect(authorizedRequest('/api/projects/private-id/?code=private'))
      .rejects.toMatchObject({ status: 503, message: 'Закрытые данные' });

    expect(log).toHaveBeenCalledExactlyOnceWith({
      component: 'frontend', section: 'other', event: 'api_error', status: 503, request_id: id,
    });
  });

  it('не выводит в журнал HTML прокси и произвольный текст из X-Request-ID', async () => {
    const log = vi.spyOn(console, 'error').mockImplementation(() => {});
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('<html>private</html>', {
      status: 502, headers: { 'X-Request-ID': 'private-token' },
    })));

    await expect(request('/me/')).rejects.toMatchObject({ status: 502 });
    expect(log).toHaveBeenCalledExactlyOnceWith({
      component: 'frontend', section: 'other', event: 'api_error', status: 502,
    });
  });

  it('отличает сетевой сбой от обычного отказа в доступе', async () => {
    const log = vi.spyOn(console, 'error').mockImplementation(() => {});
    vi.stubGlobal('fetch', vi.fn()
      .mockResolvedValueOnce(jsonResponse({}, 401))
      .mockRejectedValueOnce(new TypeError('private-url')));

    await expect(request('/refresh/')).rejects.toMatchObject({ status: 401 });
    await expect(request('/me/')).rejects.toThrow('Сервер недоступен');
    expect(log).toHaveBeenCalledExactlyOnceWith({
      component: 'frontend', section: 'other', event: 'network_error',
    });
  });
});

describe('authorizedRequest', () => {
  it('не повторяет PATCH, если refresh вернул пользователя из другой вкладки', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({}, 401))
      .mockResolvedValueOnce(jsonResponse({
        access: 'other-token', user: { name: 'Елена', email: 'elena@example.test' },
      }))
      .mockResolvedValueOnce(jsonResponse({ ok: true }));
    vi.stubGlobal('fetch', fetchMock);
    saveSession({ access: 'old-token', user });
    const listener = vi.fn();
    const unsubscribe = subscribeToSession(listener);
    try {
      await expect(authorizedRequest('/me/', { method: 'PATCH' })).rejects.toMatchObject({ status: 401 });
      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(listener).toHaveBeenCalledExactlyOnceWith(null);
    } finally {
      unsubscribe();
    }
  });

  it('после выхода игнорирует запоздалое обновление сессии и не повторяет запись', async () => {
    const pending = deferred();
    const listener = vi.fn();
    const unsubscribe = subscribeToSession(listener);
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(jsonResponse({}, 401))
      .mockReturnValueOnce(pending.promise);
    vi.stubGlobal('fetch', fetchMock);
    try {
      saveSession({ access: 'old', user });
      const request = authorizedRequest('/me/', { method: 'PATCH' });
      await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
      const refresh = refreshSession();
      clearSession();
      pending.resolve(jsonResponse({ access: 'expired', user }));
      await refresh;
      await expect(request).rejects.toMatchObject({ status: 401 });
      expect(listener).toHaveBeenLastCalledWith(null);
      expect(fetchMock).toHaveBeenCalledTimes(2);
    } finally {
      unsubscribe();
    }
  });

  it('добавляет access-токен только в Authorization', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ ok: true }));
    const localStorageMock = { setItem: vi.fn() };
    const sessionStorageMock = { setItem: vi.fn() };
    vi.stubGlobal('fetch', fetchMock);
    vi.stubGlobal('localStorage', localStorageMock);
    vi.stubGlobal('sessionStorage', sessionStorageMock);

    saveSession({ access: 'access-token', user });
    await authorizedRequest('/me/');

    expect(fetchMock).toHaveBeenCalledWith('/api/auth/me/', expect.objectContaining({
      credentials: 'include',
      headers: expect.objectContaining({ Authorization: 'Bearer access-token' }),
    }));
    expect(localStorageMock.setItem).not.toHaveBeenCalled();
    expect(sessionStorageMock.setItem).not.toHaveBeenCalled();
  });

  it('возвращает пустой объект для успешного ответа 204 без JSON', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(null, { status: 204 })));
    saveSession({ access: 'access-token', user });

    await expect(authorizedRequest('/api/knowledge/library/book-id/', {
      method: 'DELETE',
    })).resolves.toEqual({});
  });

  it('объединяет refresh для двух параллельных 401', async () => {
    const refreshResponse = deferred();
    const calls = [];

    // Оба первых запроса успевают получить 401, пока refresh удерживается вручную.
    const fetchMock = vi.fn((url, options) => {
      calls.push({ url, authorization: options.headers?.Authorization });

      if (url === '/api/auth/refresh/') return refreshResponse.promise;
      if (options.headers?.Authorization === 'Bearer old-token') {
        return Promise.resolve(jsonResponse({ detail: 'Токен истёк' }, 401));
      }

      return Promise.resolve(jsonResponse({ ok: true }));
    });
    vi.stubGlobal('fetch', fetchMock);
    saveSession({ access: 'old-token', user });

    const firstRequest = authorizedRequest('/first/');
    const secondRequest = authorizedRequest('/second/');

    // Один незавершённый refresh должен быть общим для обоих запросов.
    await vi.waitFor(() => {
      expect(calls.filter(({ url }) => url === '/api/auth/refresh/')).toHaveLength(1);
    });
    expect(calls.filter(({ url }) => url !== '/api/auth/refresh/')).toHaveLength(2);

    refreshResponse.resolve(jsonResponse({ access: 'new-token', user }));
    await expect(Promise.all([firstRequest, secondRequest])).resolves.toEqual([
      { ok: true },
      { ok: true },
    ]);

    expect(calls.filter(({ url }) => url === '/api/auth/refresh/')).toHaveLength(1);
    expect(fetchMock).toHaveBeenCalledWith('/api/auth/refresh/', expect.objectContaining({
      method: 'POST',
      credentials: 'include',
    }));
    expect(calls.filter(({ authorization }) => authorization === 'Bearer new-token')).toEqual([
      { url: '/api/auth/first/', authorization: 'Bearer new-token' },
      { url: '/api/auth/second/', authorization: 'Bearer new-token' },
    ]);
  });

  it('повторяет запрос один раз и очищает сессию после второго 401', async () => {
    const sessionListener = vi.fn();
    const unsubscribe = subscribeToSession(sessionListener);
    const protectedCalls = [];
    let refreshCalls = 0;

    const fetchMock = vi.fn((url, options) => {
      if (url === '/api/auth/refresh/') {
        refreshCalls += 1;
        return Promise.resolve(jsonResponse({ access: 'new-token', user }));
      }

      protectedCalls.push(options.headers?.Authorization);
      return Promise.resolve(jsonResponse({ detail: 'Нет доступа' }, 401));
    });
    vi.stubGlobal('fetch', fetchMock);
    saveSession({ access: 'old-token', user });
    sessionListener.mockClear();

    await expect(authorizedRequest('/me/')).rejects.toMatchObject({ status: 401 });

    expect(protectedCalls).toEqual(['Bearer old-token', 'Bearer new-token']);
    expect(refreshCalls).toBe(1);
    expect(sessionListener).toHaveBeenLastCalledWith(null);

    fetchMock.mockResolvedValueOnce(jsonResponse({ ok: true }));
    await authorizedRequest('/after-session-loss/');
    expect(fetchMock.mock.calls.at(-1)[1].headers).not.toHaveProperty('Authorization');

    unsubscribe();
  });

  it('получает защищённый файл с тем же access-токеном', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response('private-image', {
      headers: { 'Content-Type': 'image/png' },
    }));
    vi.stubGlobal('fetch', fetchMock);
    saveSession({ access: 'access-token', user });

    const result = await authorizedBlobRequest('/api/knowledge/article-images/image-id/');

    expect(await result.text()).toBe('private-image');
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/knowledge/article-images/image-id/',
      expect.objectContaining({
        credentials: 'include',
        headers: expect.objectContaining({ Authorization: 'Bearer access-token' }),
      }),
    );
  });
});
