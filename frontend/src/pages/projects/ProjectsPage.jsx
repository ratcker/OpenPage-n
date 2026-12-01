import { useEffect, useState } from 'react';
import { Link, useLocation } from 'react-router-dom';

import SiteLayout from '../../components/SiteLayout.jsx';
import { displayDomain } from './projectDomain.js';
import useProjects from './useProjects.js';

const registrationLabels = {
  pending: 'Ожидает регистрации',
  registered: 'Зарегистрирован',
  failed: 'Ошибка регистрации',
};

const buildLabels = {
  pending: 'В очереди',
  running: 'Выполняется',
  succeeded: 'Сборка успешна',
  failed: 'Ошибка сборки',
  superseded: 'Сборка устарела',
};

const deletionLabels = {
  deleting: 'Проект удаляется',
  deleted: 'Проект удалён',
};

const notices = {
  created: 'Проект зарегистрирован.',
  saved: 'Проект сохранён. Engine не подтвердил регистрацию.',
  limit: 'У вас уже есть проект. На аккаунт доступен один проект.',
};

function ProjectId({ id }) {
  const [message, setMessage] = useState('');

  async function copyId() {
    setMessage('');
    try {
      await navigator.clipboard.writeText(id);
      setMessage('UUID скопирован.');
    } catch {
      setMessage('Не удалось скопировать UUID. Его можно выделить и скопировать вручную.');
    }
  }

  return (
    <div className="project-id">
      <span>UUID <code>{id}</code></span>
      <button type="button" className="projects-button" onClick={copyId}>Копировать UUID</button>
      <span role="status">{message}</span>
    </div>
  );
}

export default function ProjectsPage() {
  const { state } = useLocation();
  const { projects, loading, error, reload } = useProjects();
  const notice = state?.notice;
  const project = projects?.[0];
  const isDeleting = project?.deletion_status === 'deleting';
  const isDeleted = project?.deletion_status === 'deleted';
  const deletionLabel = isDeleting || isDeleted ? deletionLabels[project.deletion_status] : null;
  const shouldRefresh = isDeleting || (!isDeleted && (
    project?.registration_status === 'pending'
    || (project?.registration_status === 'registered'
      && [null, 'pending', 'running'].includes(project.build_status))
  ));
  const createLink = <Link className="primary-button" to="/projects/new">Создать проект</Link>;

  useEffect(() => {
    if (!shouldRefresh || loading || (error && !isDeleting)) return undefined;
    const timer = window.setTimeout(reload, 15000);
    return () => window.clearTimeout(timer);
  }, [shouldRefresh, isDeleting, loading, error, reload]);

  return (
    <SiteLayout>
      <div className="container projects-page">
        <Link className="projects-back" to="/hub">← Хаб</Link>
        <header className="projects-heading">
          <h1>Мои проекты</h1>
          {isDeleted ? createLink : project && (
            <button type="button" className="projects-button" onClick={reload} disabled={loading}>
              {loading ? 'Обновляем…' : 'Обновить статус'}
            </button>
          )}
        </header>

        {Object.hasOwn(notices, notice) && (
          <p className="projects-notice" role="status">{notices[notice]}</p>
        )}
        {loading && projects === null && <p role="status">Загружаем проекты…</p>}
        {error && (
          <div className="projects-panel" role="alert">
            <p>{project ? 'Не удалось обновить статус.' : 'Не удалось загрузить проекты.'}</p>
            {!project && (
              <button type="button" className="projects-button" onClick={reload}>
                Повторить
              </button>
            )}
          </div>
        )}
        {projects?.length === 0 && !error && !loading && (
          <section className="projects-panel">
            <h2>У вас пока нет проектов</h2>
            <p>Подключите репозиторий, чтобы создать проект.</p>
            {createLink}
          </section>
        )}
        {project && (
          <article className="projects-panel project-card">
            <h2>{project.name}</h2>
            {project.registration_status === 'registered' && <ProjectId key={project.id} id={project.id} />}
            <dl>
              <div>
                <dt>Репозиторий</dt>
                <dd><a href={project.repo_url}>{project.repo_url}</a></dd>
              </div>
              <div>
                <dt>Домен</dt>
                <dd>
                  {project.domain ? <code>{displayDomain(project.domain)}</code> : 'Домен не указан'}
                </dd>
              </div>
              {!deletionLabel && (
                <div>
                  <dt>Регистрация</dt>
                  <dd>{registrationLabels[project.registration_status] ?? 'Статус недоступен'}</dd>
                </div>
              )}
              <div>
                <dt>{deletionLabel ? 'Состояние' : 'Сборка'}</dt>
                <dd aria-live="polite">
                  {deletionLabel ?? buildLabels[project.build_status] ?? 'Статус сборки недоступен'}
                </dd>
              </div>
            </dl>
          </article>
        )}
      </div>
    </SiteLayout>
  );
}
