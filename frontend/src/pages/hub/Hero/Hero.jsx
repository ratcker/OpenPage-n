import { Link } from 'react-router-dom';

export default function Hero() {
  return (
    <section className="container hub-intro" aria-labelledby="hub-title">
      <h1 id="hub-title">Хаб</h1>
      <div className="stroke-start">
        <svg className="stroke-study" viewBox="0 0 440 250" aria-hidden="true">
          <path fill="var(--art-four)" d="M287 37h67l60 60v115h-74l-53-53z" />
          <path fill="var(--art-three)" d="M219 37h68v122l53 53h-81l-40-40z" />
          <path fill="var(--art-two)" d="M149 37h70v135l40 40h-79l-31-31z" />
          <path fill="var(--art-one)" d="M79 37h70v144l31 31H79z" />
          <path fill="none" stroke="var(--panel)" strokeOpacity=".35" strokeWidth="1.5" d="M79 37v175m70-175v144m70-144v135m68-135v122" />
        </svg>
        <div>
          <h2>Разместить проект</h2>
          <p>Запуск приложения из Git-репозитория.</p>
          <div className="hub-actions">
            <Link className="primary-button" to="/projects/new">Новый проект <span aria-hidden="true">＋</span></Link>
            <Link className="projects-button" to="/projects">Мои проекты</Link>
          </div>
        </div>
      </div>
    </section>
  );
}
