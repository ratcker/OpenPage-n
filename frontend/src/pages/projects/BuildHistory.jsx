import { useEffect, useState } from 'react';
import { getBuilds, startBuild } from '../../api/projects.js';

const failures = {
  transient: 'Временная ошибка',
  permanent: 'Требуется исправление',
  unknown: 'Причина не определена',
};

function Build({ build, labels }) {
  const retry = build.status === 'pending' && build.attempt > 1;
  return (
    <li>
      <div className="ribbon-heading">
        <code>{build.sha.slice(0, 10)} · конф. {build.config_revision} · попытка {build.attempt}</code>
        <span>{labels[build.status]}</span>
      </div>
      <small>{new Date(build.created_at).toLocaleString('ru-RU')}</small>
      {retry && <p>Автоповтор не раньше {new Date(build.ready_at).toLocaleString('ru-RU')}</p>}
      {build.failed_service && <p>{build.failed_service} · {failures[build.failure_kind] ?? failures.unknown}</p>}
      {Object.entries(build.diagnostics).map(([service, steps]) => (
        <div key={service} className="build-log">
          {steps.map((step, index) => (
            <div key={index}>
              {service} / {step.stage} · {step.reason}
              {step.exit_code != null && ` · код ${step.exit_code}`}
              {step.events?.map((event) => <div key={event}>↳ {event}</div>)}
            </div>
          ))}
        </div>
      ))}
    </li>
  );
}

export default function BuildHistory({ project, labels, reload }) {
  const [open, setOpen] = useState(false);
  const [history, setHistory] = useState(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [submitError, setSubmitError] = useState('');
  const [busy, setBusy] = useState(false);
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    if (!open) return;
    let active = true;
    getBuilds(project.id).then((data) => {
      if (!active) return;
      setHistory(data);
      setLoadFailed(false);
    }).catch(() => {
      if (active) setLoadFailed(true);
    });
    return () => { active = false; };
  }, [open, project, refresh]);

  async function submit() {
    setBusy(true);
    setSubmitError('');
    try {
      await startBuild(project.id, history);
      setHistory(null);
      reload();
    } catch (e) {
      setSubmitError(e.message);
    } finally {
      setRefresh((n) => n + 1);
      setBusy(false);
    }
  }

  const latest = history?.builds[0];
  const current = latest && latest.id === history.last_build_id;
  const running = current && ['pending', 'running'].includes(latest.status);
  const retry = current && latest.status === 'failed' && latest.config_revision === history.config_revision;

  return (
    <details className="project-technical build-history" onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary>Сборки и диагностика</summary>
      {submitError && <p role="alert">{submitError}</p>}
      {loadFailed && <p role="alert">История сборок недоступна.</p>}
      {!history && !loadFailed && <p>Загружаем историю…</p>}
      {history && !history.sha && <p>Ожидаем первую ревизию репозитория.</p>}
      {history?.sha && (
        <div className="ribbon-heading">
          <code>HEAD {history.sha.slice(0, 10)} · конф. {history.config_revision}</code>
          {history.enabled && !running && (
            <button type="button" className="projects-button" disabled={busy} onClick={submit}>
              {busy ? 'Отправляем…' : retry ? 'Повторить сборку' : 'Собрать текущий SHA'}
            </button>
          )}
        </div>
      )}
      <ol>{history?.builds.map((build) => <Build key={build.id} build={build} labels={labels} />)}</ol>
    </details>
  );
}
