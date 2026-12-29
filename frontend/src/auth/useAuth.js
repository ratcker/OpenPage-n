import { createContext, useContext } from 'react';

export const AuthContext = createContext(null);

export function useSessionRecovery() {
  return useContext(AuthContext)?.recovery ?? 0;
}

export default function useAuth() {
  const auth = useContext(AuthContext);

  if (!auth) throw new Error('useAuth должен использоваться внутри AuthProvider.');
  return auth;
}
