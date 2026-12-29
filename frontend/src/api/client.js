import { logError } from '../logging.js';

const AUTH_URL = '/api/auth';

let accessToken = '';
let sessionEmail = '';
let refreshPromise = null;
let sessionListener = null;
let sessionVersion = 0;

function errorMessage(data) {
  if (!data || typeof data !== 'object') return '';

  const fieldError = Object.values(data).find(
    (value) => typeof value === 'string' || Array.isArray(value),
  );

  const message = data.detail
    || data.non_field_errors?.[0]
    || (Array.isArray(fieldError) ? fieldError[0] : fieldError);
  return typeof message === 'string' ? message : '';
}

export function invalidResponse(response) {
  logError('invalid_api_response', response);
  return new Error('Сервер вернул некорректный ответ.');
}

function resolveApiUrl(path) {
  return path.startsWith('/api/') ? path : `${AUTH_URL}${path}`;
}

async function fetchResponse(path, options = {}) {
  try {
    return await fetch(resolveApiUrl(path), {
      credentials: 'include',
      ...options,
    });
  } catch {
    if (!options.signal?.aborted) logError('network_error');
    throw new Error('Сервер недоступен. Попробуйте позже.');
  }
}

async function readResponse(response) {
  if (response.status === 204 || response.status === 205) return {};

  let data;
  try {
    data = await response.json();
  } catch {
    // Прокси может вернуть HTML с кодом 200. Не передаём его в компоненты как успешный ответ.
    if (response.ok) throw invalidResponse(response);
    data = {};
  }

  if (!response.ok) {
    if (response.status >= 500) logError('api_error', response);
    const error = new Error(errorMessage(data) || 'Не удалось выполнить запрос.');
    error.status = response.status;
    error.data = data;
    throw error;
  }

  return data;
}

export async function request(path, options = {}) {
  return readResponse(await fetchResponse(path, options));
}

// Сессия сообщает провайдеру только о пользователе, но не раскрывает токен.
export function subscribeToSession(update, unavailable) {
  const listener = { update, unavailable };
  sessionListener = listener;

  return () => {
    if (sessionListener === listener) sessionListener = null;
  };
}

function applySession(session, refreshing = false) {
  if (typeof session?.access !== 'string' || !session.access.trim()
    || typeof session.user?.name !== 'string'
    || typeof session.user.email !== 'string' || !session.user.email.trim()) {
    throw invalidResponse();
  }
  // Cookie общая для вкладок. Нельзя повторить запрос с токеном другого аккаунта.
  if (refreshing && sessionEmail && sessionEmail !== session.user.email) {
    clearSession();
    return;
  }
  sessionEmail = session.user.email;
  accessToken = session.access;
  sessionListener?.update(session.user);
  return session;
}

// Смена токена при обычном refresh не прерывает отложенные действия пользователя.
export function getSessionVersion() {
  return sessionVersion;
}

export function saveSession(session) {
  applySession(session);
  sessionVersion++;
  refreshPromise = null;
}

export function clearSession() {
  sessionVersion++;
  refreshPromise = null;
  accessToken = '';
  sessionEmail = '';
  sessionListener?.update(null);
}

// Все одновременные обновления используют один Promise.
export function refreshSession() {
  if (!refreshPromise) {
    const version = sessionVersion;
    refreshPromise = request('/refresh/', { method: 'POST' })
      .then((session) => {
        // Запоздалый ответ не должен вернуть пользователя после выхода или сменить аккаунт.
        if (version === sessionVersion) return applySession(session, true);
      })
      .catch((error) => {
        if (version === sessionVersion) {
          if (error.status === 401 || error.status === 403) clearSession();
          else sessionListener?.unavailable?.();
        }
        throw error;
      })
      .finally(() => {
        if (version === sessionVersion) refreshPromise = null;
      });
  }

  return refreshPromise;
}

async function authorizedResponse(path, options = {}, isRetry = false) {
  const version = sessionVersion;
  const token = accessToken;
  const response = await fetchResponse(path, {
    ...options,
    headers: {
      ...options.headers,
      ...(token && { Authorization: `Bearer ${token}` }),
    },
  });

  if (response.status !== 401 || version !== sessionVersion) return response;
  if (isRetry) {
    if (token === accessToken) clearSession();
    return response;
  }

  if (token === accessToken) await refreshSession();
  if (version !== sessionVersion) return response;
  return authorizedResponse(path, options, true);
}

// Защищённый запрос обновляет токен и повторяется только один раз.
export async function authorizedRequest(path, options = {}) {
  return readResponse(await authorizedResponse(path, options));
}

export async function authorizedRequestWithHeaders(path, options = {}) {
  const response = await authorizedResponse(path, options);
  return { data: await readResponse(response), headers: response.headers };
}

// Изображение получает тот же Bearer-токен, но возвращается как Blob, а не JSON.
export async function authorizedBlobRequest(path) {
  const response = await authorizedResponse(path);
  if (!response.ok) await readResponse(response);
  return response.blob();
}
