import { Link, useLocation } from 'react-router-dom';

import BrandMark from '../BrandMark.jsx';
import { ProfileIcon, HubIcon, ProjectIcon, BookIcon, ArticleIcon } from '../Icons.jsx';
import ThemeToggle from '../ThemeToggle/ThemeToggle.jsx';

const sections = [
  ['/hub', 'Хаб', <HubIcon />],
  ['/projects', 'Мои проекты', <ProjectIcon />],
  ['/knowledge', 'База знаний', <BookIcon />],
  ['/knowledge?tab=articles', 'Статьи', <ArticleIcon />],
];

export default function Header() {
  const { pathname, search } = useLocation();
  const articles = pathname.startsWith('/knowledge/articles/') ||
    (pathname === '/knowledge' && new URLSearchParams(search).get('tab') === 'articles');
  const current = articles ? sections[3][0] : sections.find(([path]) =>
    pathname === path || pathname.startsWith(path + '/'))?.[0];
  return (
    <header className="header">
      <div className="container header-inner">
        <Link to="/" aria-label="ОпенПейч, хаб"><BrandMark /></Link>
        <nav className="nav" aria-label="Разделы ОпенПейча">
          {sections.map(([path, label, icon]) => (
            <Link to={path} key={path} aria-current={current === path ? 'page' : undefined}>
              {icon}{label}
            </Link>
          ))}
        </nav>
        <div className="header-actions">
          <Link
            className="profile"
            to="/profile"
            aria-label="Аккаунт"
            aria-current={pathname === '/profile' ? 'page' : undefined}
          >
            <ProfileIcon />
          </Link>
          <ThemeToggle />
        </div>
      </div>
    </header>
  );
}
