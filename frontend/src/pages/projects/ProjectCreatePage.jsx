import { Link, Navigate } from 'react-router-dom';

import SiteLayout from '../../components/SiteLayout.jsx';
import ProjectForm from './ProjectForm.jsx';
import useProjects from './useProjects.js';

export default function ProjectCreatePage() {
  const { projects, baseDomain, registrationAvailable, loading, error, reload } = useProjects();

  if (projects?.some((project) => project.deletion_status !== 'deleted')) {
    return <Navigate to="/projects" replace state={{ notice: 'limit' }} />;
  }

  return (
    <SiteLayout>
      <div className="container projects-page">
        <Link className="projects-back" to="/projects">← Мои проекты</Link>
        <header className="projects-heading">
          <h1>Создание проекта</h1>
        </header>
        {loading && !projects && <p role="status">Загружаем проекты…</p>}
        {(error || registrationAvailable === false) && (
          <div className="projects-panel" role="alert">
            <p>{error
              ? 'Не удалось проверить наличие проекта.'
              : 'Создание проектов временно недоступно. Попробуйте позже.'}</p>
            <button type="button" className="projects-button" onClick={reload} disabled={loading}>
              {loading ? 'Проверяем…' : 'Повторить'}
            </button>
          </div>
        )}
        {projects && (
          <ProjectForm
            baseDomain={baseDomain}
            canSubmit={registrationAvailable && !loading && !error}
          />
        )}
      </div>
    </SiteLayout>
  );
}
