import { useEffect, useState } from 'react';
import { Link, useLocation } from 'react-router-dom';

import SiteLayout from '../../components/SiteLayout.jsx';
import { projectAddress } from './projectDomain.js';
import BuildHistory from './BuildHistory.jsx';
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

function ProjectServices({ project }) {
  return (
    <details className="project-technical project-services" open>
      <summary>Сервисы проекта</summary>
      <dl>
        {Object.entries(project.services).map(([name, service]) => (
          <div key={service.id}>
            <dt>
              <code>{service.port ? `${name}:${service.port}` : name}</code>
              {service.database_access && <small>Доступ к БД</small>}
            </dt>
            <dd>
              {service.routes.length ? (
                <span>Публичные маршруты {service.routes.map(path => <code key={path}>{path}</code>)}</span>
              ) : service.port ? 'Доступен внутри проекта' : 'Фоновый сервис'}
              <small>Dockerfile <code>{service.dockerfile}</code> · Контекст <code>{service.context}</code></small>
            </dd>
          </div>
        ))}
      </dl>
      <p>PostgreSQL {project.postgresql_enabled ? 'включена' : 'отключена'}</p>
    </details>
  );
}

export default function ProjectsPage() {
  const { state } = useLocation();
  const { projects, removed, loading, error, reload } = useProjects();
  const notice = state?.notice;
  const isDeleted = removed || projects?.[0]?.deletion_status === 'deleted';
  const project = isDeleted ? null : projects?.[0];
  const isDeleting = project?.deletion_status === 'deleting';
  const shouldRefresh = isDeleting || project?.registration_status === 'pending'
    || (project?.registration_status === 'registered'
      && [null, 'pending', 'running'].includes(project.build_status));
  const registrationIssue = ['pending', 'failed'].includes(project?.registration_status);
  const statusLabel = isDeleting ? 'Проект удаляется' : (registrationIssue
    ? registrationLabels[project.registration_status]
    : buildLabels[project?.build_status] ?? 'Статус сборки недоступен');
  const createLink = <Link className="primary-button" to="/projects/new">Создать проект</Link>;

  useEffect(() => {
    // Во время удаления продолжаем опрос даже после временного сбоя API.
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
        </header>

        {project && (!isDeleting || notice === 'limit') && Object.hasOwn(notices, notice) && (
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
        {(isDeleted || projects?.length === 0) && !error && !loading && (
          <section className="projects-panel">
            <h2 aria-live="polite">{isDeleted ? 'Проект удалён' : 'У вас пока нет проектов'}</h2>
            <p>Подключите репозиторий, чтобы создать проект.</p>
            {createLink}
          </section>
        )}
        {project && (
          <article className="project-ribbon">
            <header className="ribbon-heading">
              <h2>{project.name}</h2>
              <div className="ribbon-status">
                <span className="build-state" data-state={isDeleting ? 'deleting' : registrationIssue ? project.registration_status : project.build_status} aria-live="polite">
                  {statusLabel}
                </span>
                <button type="button" className="projects-button" onClick={reload} disabled={loading}>
                  {loading ? 'Обновляем…' : 'Обновить статус'}
                </button>
              </div>
            </header>
            <dl className="ribbon-track">
              <div>
                <dt>Репозиторий</dt>
                <dd><a href={project.repo_url}>{project.repo_url}</a></dd>
              </div>
              <div>
                <dt>Домен</dt>
                <dd>{project.domain ? <code>{projectAddress(project.domain)}</code> : 'Домен не указан'}</dd>
              </div>
            </dl>
            {!isDeleting && <ProjectServices project={project} />}
            {!isDeleting && project.registration_status === 'registered' && (
              <BuildHistory key={project.id} project={project} labels={buildLabels} reload={reload} />
            )}
            {(!isDeleting || project.registration_status === 'registered') && (
              <details className="project-technical">
                <summary>Технические сведения</summary>
                {!isDeleting && <p>Регистрация · {registrationLabels[project.registration_status] ?? 'Статус недоступен'}</p>}
                {!isDeleting && Object.entries(project.services).map(([name, service]) => (
                  <p key={service.id}>ID сервиса {name} <code>{service.id}</code></p>
                ))}
                {project.registration_status === 'registered' && <ProjectId key={project.id} id={project.id} />}
              </details>
            )}
          </article>
        )}
      </div>
    </SiteLayout>
  );
}
