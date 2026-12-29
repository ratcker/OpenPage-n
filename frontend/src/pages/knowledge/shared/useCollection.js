import { useCallback, useEffect, useRef, useState } from 'react';

import { useSessionRecovery } from '../../../auth/useAuth.js';

const empty = { status: 'loading', items: [], count: 0, next: null, previous: null };

export default function useCollection(loadPage, page, enabled = true) {
  const recovery = useSessionRecovery();
  const [state, setState] = useState(empty);
  const requestId = useRef(0);

  const reload = useCallback(async () => {
    const id = ++requestId.current;
    try {
      const { results, count, next, previous } = await loadPage(page);
      if (id === requestId.current) {
        setState({ status: 'success', items: results, count, next, previous });
      }
    } catch {
      if (id === requestId.current) setState({ ...empty, status: 'error' });
    }
  }, [loadPage, page]);

  useEffect(() => {
    if (!enabled) return;
    setState(empty);
    reload();
    return () => {
      // Не принимаем ответ со старой страницы или вкладки.
      requestId.current += 1;
    };
  }, [enabled, reload, recovery]);

  return { state, setState, reload };
}
