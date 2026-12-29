import { useCallback, useEffect, useState } from 'react';

import { getProjects } from '../../api/projects.js';
import { useSessionRecovery } from '../../auth/useAuth.js';

export default function useProjects() {
  const recovery = useSessionRecovery();
  const [result, setResult] = useState({ projects: null });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState(false);
  const [attempt, setAttempt] = useState(0);

  const reload = useCallback(() => setAttempt((value) => value + 1), []);

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError(false);
    getProjects()
      .then((data) => {
        if (active) {
          setResult((previous) => ({
            ...data,
            removed: previous.projects?.length > 0 && data.projects.length === 0,
          }));
        }
      })
      .catch(() => {
        if (active) setError(true);
      })
      .finally(() => {
        if (active) setLoading(false);
      });

    return () => {
      active = false;
    };
  }, [attempt, recovery]);

  return { ...result, loading, error, reload };
}
