import { Link, Navigate } from 'react-router-dom';

import SiteLayout from '../../components/SiteLayout.jsx';
import ProjectForm from './ProjectForm.jsx';
import useProjects from './useProjects.js';

export default function ProjectCreatePage() {
  const { projects, loading, error, reload } = useProjects();

  if (projects?.some((project) => project.deletion_status !== 'deleted')) {
    return <Navigate to="/projects" replace state={{ notice: 'limit' }} />;
  }

  return (
    <SiteLayout>
      <div className="container projects-page project-create">
        <Link className="projects-back" to="/projects">← Мои проекты</Link>
        <header className="projects-heading">
          <h1>Создание проекта</h1>
        </header>
        {loading && <p role="status">Загружаем проекты…</p>}
        {error && (
          <div className="projects-panel" role="alert">
            <p>Не удалось проверить наличие проекта.</p>
            <button type="button" className="projects-button" onClick={reload}>Повторить</button>
          </div>
        )}
        {projects && !loading && !error && <ProjectForm />}
      </div>
    </SiteLayout>
  );
}
