import { useCallback, useEffect, useMemo, useState } from 'react';

import {
  clearSession,
  refreshSession,
  saveSession,
  subscribeToSession,
} from '../api/client.js';
import {
  login as requestLogin,
  logout as requestLogout,
} from '../api/auth.js';
import { AuthContext } from './useAuth.js';

export default function AuthProvider({ children }) {
  const [session, setSession] = useState({ status: 'loading', user: null, recovery: 0 });
  const [retrying, setRetrying] = useState(false);

  useEffect(() => {
    const unsubscribe = subscribeToSession(user => {
      setSession(previous => ({
        user,
        status: user ? 'authenticated' : 'anonymous',
        // После сбоя обновляем данные открытой страницы без повторной отправки форм.
        recovery: previous.recovery + (previous.unavailable && previous.user && user ? 1 : 0),
      }));
    }, () => {
      setSession(previous => ({
        ...previous,
        unavailable: true,
        status: previous.user ? 'authenticated' : 'unavailable',
      }));
    });

    // В StrictMode эффект запускается дважды. Оба вызова ждут один запрос обновления сессии.
    refreshSession().catch(() => {});

    return unsubscribe;
  }, []);

  async function retry() {
    setRetrying(true);
    await refreshSession().catch(() => {});
    setRetrying(false);
  }

  const login = useCallback(async (email, password) => {
    const session = await requestLogin(email, password);
    saveSession(session);
    return session.user;
  }, []);

  const logout = useCallback(async () => {
    await requestLogout();
    clearSession();
  }, []);

  const value = useMemo(
    () => ({ ...session, login, logout }),
    [session, login, logout],
  );

  return (
    <AuthContext.Provider value={value}>
      {session.unavailable && (
        <div className="session-notice" role="alert">
          Не удалось проверить сессию. Проверьте соединение и повторите попытку.
          <button type="button" className="primary-button" disabled={retrying} onClick={retry}>
            {retrying ? 'Проверяем…' : 'Повторить'}
          </button>
        </div>
      )}
      {children}
    </AuthContext.Provider>
  );
}
