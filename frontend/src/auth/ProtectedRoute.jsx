import { Navigate, Outlet, useLocation } from 'react-router-dom';

import useAuth from './useAuth.js';

export function SessionLoading() {
  return <div className="session-loading" role="status">Проверяем сессию…</div>;
}

export default function ProtectedRoute() {
  const { status } = useAuth();
  const location = useLocation();

  if (status === 'loading') return <SessionLoading />;
  if (status === 'unavailable') return null;
  if (status === 'anonymous') {
    return <Navigate to="/login" state={{ from: location }} replace />;
  }

  return <Outlet />;
}
