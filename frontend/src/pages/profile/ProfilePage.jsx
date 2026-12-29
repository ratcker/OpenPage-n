import { useState } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';

import useAuth from '../../auth/useAuth.js';
import { ProfileIcon } from '../../components/Icons.jsx';
import InitialsAvatar from '../../components/InitialsAvatar.jsx';
import SiteLayout from '../../components/SiteLayout.jsx';

const accountSections = [
  {
    id: 'details',
    href: '/profile',
    label: 'Личные данные',
    title: 'Личные данные',
    icon: <ProfileIcon />,
    Content: AccountDetails,
  },
  {
    id: 'session',
    href: '/profile?section=session',
    label: 'Сессия',
    title: 'Управление сессией',
    icon: (
      <svg viewBox="0 0 24 24" aria-hidden="true">
        <rect x="3" y="4" width="18" height="13" rx="1.5" />
        <path d="M8 21h8m-4-4v4" />
      </svg>
    ),
    Content: AccountSession,
  },
];

function AccountDetails({ user }) {
  return (
    <dl className="account-details">
      <div className="account-row">
        <dt>Имя</dt>
        <dd className="account-name">
          <InitialsAvatar className="account-avatar" name={user.name} />
          <span>{user.name}</span>
        </dd>
      </div>
      <div className="account-row">
        <dt>Электронная почта</dt>
        <dd>{user.email}</dd>
      </div>
    </dl>
  );
}

function AccountSession({ isLoading, logoutFailed, onLogout }) {
  return (
    <>
      <div className="account-row account-session">
        <div>
          <h3>Текущая сессия</h3>
          <p>Выход завершит сеанс в этом браузере.</p>
        </div>
        <button
          className="account-logout"
          type="button"
          disabled={isLoading}
          onClick={onLogout}
        >
          <svg viewBox="0 0 24 24" aria-hidden="true">
            <path d="M10 4H4v16h6m-1-8h12m-5-5 5 5-5 5" />
          </svg>
          {isLoading ? 'Выходим…' : 'Выйти'}
        </button>
      </div>
      {logoutFailed && (
        <p className="account-error" role="alert">
          Сервер не подтвердил выход. Сеанс может оставаться активным. Попробуйте выйти ещё раз.
        </p>
      )}
    </>
  );
}

export default function ProfilePage() {
  const { user, logout } = useAuth();
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const [isLoading, setIsLoading] = useState(false);
  const [logoutFailed, setLogoutFailed] = useState(false);
  const section = accountSections.find(({ id }) => id === searchParams.get('section')) ?? accountSections[0];
  const { Content } = section;

  async function handleLogout() {
    setIsLoading(true);
    setLogoutFailed(false);
    try {
      await logout();
      navigate('/', { replace: true });
    } catch {
      setLogoutFailed(true);
      setIsLoading(false);
    }
  }

  return (
    <SiteLayout>
      <div className="container account-page">
        <h1>Аккаунт</h1>
        <div className="account-layout">
          <nav className="account-nav" aria-label="Разделы аккаунта">
            {accountSections.map(({ id, href, label, icon }) => (
              <Link key={id} to={href} aria-current={section.id === id ? 'page' : undefined}>
                {icon}
                {label}
              </Link>
            ))}
          </nav>
          <section className="account-panel" aria-labelledby="account-section-title">
            <h2 id="account-section-title">{section.title}</h2>
            <Content
              user={user}
              isLoading={isLoading}
              logoutFailed={logoutFailed}
              onLogout={handleLogout}
            />
          </section>
        </div>
      </div>
    </SiteLayout>
  );
}
