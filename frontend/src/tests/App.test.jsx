import { StrictMode } from 'react';
import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import {
  createMemoryRouter,
  MemoryRouter,
  RouterProvider,
} from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';

import App from '../App.jsx';
import { authorizedRequest, clearSession } from '../api/client.js';
import AuthProvider from '../auth/AuthProvider.jsx';
import {
  jsonResponse,
  mockSession as session,
  mockUser as user,
} from './testData.js';

vi.mock('../pages/knowledge/reader/ReaderPage.jsx', () => ({
  default: () => <main><h1>Публичная читалка</h1></main>,
}));

// Маленький маршрутизатор fetch держит сетевые сценарии тестов короткими.
function mockApi(handlers) {
  const fetchMock = vi.fn((url, options) => {
    const handler = handlers[url];
    if (!handler) throw new Error(`Неожиданный запрос: ${url}`);
    return handler(options);
  });

  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

function anonymousRefresh() {
  return Promise.resolve(jsonResponse({ detail: 'Нет refresh cookie' }, 401));
}

function renderApp(route, withAuth = true) {
  const application = <App />;

  return render(
    <StrictMode>
      <MemoryRouter initialEntries={[route]}>
        {withAuth ? <AuthProvider>{application}</AuthProvider> : application}
      </MemoryRouter>
    </StrictMode>,
  );
}

async function fillLoginForm(browser) {
  await browser.type(screen.getByLabelText('Почта'), user.email);
  await browser.type(screen.getByLabelText('Пароль'), 'secret-password');
  await browser.click(screen.getByRole('button', { name: 'Войти' }));
}

afterEach(() => {
  cleanup();
  clearSession();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('авторизация и маршруты', () => {
  it('после 503 восстанавливает исходный защищённый маршрут без повторного входа', async () => {
    mockApi({
      '/api/auth/refresh/': vi.fn()
        .mockResolvedValueOnce(jsonResponse({}, 503))
        .mockResolvedValueOnce(jsonResponse(session)),
    });
    renderApp('/profile?section=session');
    await screen.findByRole('alert');
    expect(screen.queryByRole('heading', { name: 'Войти' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Повторить' }));
    expect(await screen.findByRole('heading', { name: 'Управление сессией' })).toBeInTheDocument();
  });

  it('после восстановления активной сессии заново читает проекты с новым токеном', async () => {
    let expired = false;
    const projects = vi.fn(async ({ headers }) => {
      if (expired && headers.Authorization !== 'Bearer new-token') return jsonResponse({}, 401);
      return jsonResponse([{
        id: 'demo', name: expired ? 'Обновлённый проект' : 'Демо',
        repo_url: 'https://example.test/demo', domain: 'demo.example.test',
        registration_status: 'registered', deletion_status: 'active', build_status: 'succeeded',
        postgresql_enabled: false,
        services: {
          bot: { id: 'bot-id', dockerfile: 'Dockerfile', context: '.', port: null, routes: [], database_access: false },
        },
      }]);
    });
    mockApi({
      '/api/auth/refresh/': vi.fn()
        .mockResolvedValueOnce(jsonResponse(session))
        .mockResolvedValueOnce(jsonResponse({}, 503))
        .mockResolvedValueOnce(jsonResponse({ ...session, access: 'new-token' })),
      '/api/projects/': projects,
    });
    renderApp('/projects');
    await screen.findByText('Демо');
    expired = true;
    await userEvent.click(screen.getByRole('button', { name: 'Обновить статус' }));
    await screen.findByText(/Не удалось проверить сессию/);
    expect(screen.getByText('Демо')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Повторить' }));
    expect(await screen.findByText('Обновлённый проект')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(projects.mock.calls.every(([options]) => (options.method ?? 'GET') === 'GET')).toBe(true);
  });

  it('возвращает на /profile после входа с защищённого маршрута', async () => {
    const loginHandler = vi.fn(() => Promise.resolve(jsonResponse(session)));
    mockApi({
      '/api/auth/refresh/': anonymousRefresh,
      '/api/auth/login/': loginHandler,
    });
    const browser = userEvent.setup();

    renderApp('/profile');

    expect(await screen.findByRole('heading', { name: 'Войти' })).toBeInTheDocument();
    await fillLoginForm(browser);

    expect(await screen.findByRole('heading', { name: 'Аккаунт' })).toBeInTheDocument();
    expect(screen.getByText(user.name)).toBeInTheDocument();
    expect(screen.getByText(user.email)).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Моя библиотека' }))
      .not.toBeInTheDocument();
    expect(loginHandler).toHaveBeenCalledWith(expect.objectContaining({
      method: 'POST',
      credentials: 'include',
      body: JSON.stringify({ email: user.email, password: 'secret-password' }),
    }));
  });

  it('показывает настройки аккаунта по разделам и сохраняет старый выбор обложки', async () => {
    const storage = {
      getItem: vi.fn(() => 'coast'),
      setItem: vi.fn(),
      removeItem: vi.fn(),
      clear: vi.fn(),
    };
    vi.stubGlobal('localStorage', storage);
    mockApi({ '/api/auth/refresh/': () => Promise.resolve(jsonResponse(session)) });
    const browser = userEvent.setup();
    renderApp('/profile?section=session');

    expect(await screen.findByRole('heading', { name: 'Управление сессией' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Аккаунт' })).toHaveAttribute('aria-current', 'page');
    expect(screen.getByRole('link', { name: 'Сессия' })).toHaveAttribute('aria-current', 'page');
    expect(screen.getByRole('button', { name: 'Выйти' })).toBeInTheDocument();

    await browser.click(screen.getByRole('link', { name: 'Личные данные' }));
    expect(screen.getByRole('link', { name: 'Личные данные' })).toHaveAttribute('aria-current', 'page');
    const details = screen.getByRole('region', { name: 'Личные данные' });
    expect(within(details).getByText(user.email)).toBeInTheDocument();
    expect(within(details).queryByRole('textbox')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Выйти' })).not.toBeInTheDocument();
    expect(screen.queryByRole('group', { name: 'Обложка' })).not.toBeInTheDocument();
    expect(storage.setItem).not.toHaveBeenCalled();
    expect(storage.removeItem).not.toHaveBeenCalled();
    expect(storage.clear).not.toHaveBeenCalled();
  });

  it('ведёт на /hub после обычного входа', async () => {
    mockApi({
      '/api/auth/refresh/': anonymousRefresh,
      '/api/auth/login/': () => Promise.resolve(jsonResponse(session)),
    });
    const browser = userEvent.setup();

    renderApp('/login');
    await screen.findByRole('heading', { name: 'Войти' });
    await fillLoginForm(browser);

    expect(await screen.findByRole('heading', { name: 'Хаб' })).toBeInTheDocument();
  });

  it('оставляет ошибку backend видимой и не создаёт сессию', async () => {
    mockApi({
      '/api/auth/refresh/': anonymousRefresh,
      '/api/auth/login/': () => Promise.resolve(jsonResponse({ detail: 'Неверная почта или пароль' }, 400)),
    });
    const browser = userEvent.setup();

    renderApp('/login');
    await screen.findByRole('heading', { name: 'Войти' });
    await fillLoginForm(browser);

    expect(await screen.findByRole('alert')).toHaveTextContent('Неверная почта или пароль');
    expect(screen.getByRole('heading', { name: 'Войти' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Аккаунт' })).not.toBeInTheDocument();
  });

  it('показывает ошибку выхода и завершает сеанс после подтверждения сервера', async () => {
    const logoutHandler = vi.fn()
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(jsonResponse({ detail: 'Вы вышли из аккаунта.' }));
    const afterLogoutHandler = vi.fn(() => Promise.resolve(jsonResponse({ ok: true })));
    mockApi({
      '/api/auth/refresh/': () => Promise.resolve(jsonResponse(session)),
      '/api/auth/logout/': logoutHandler,
      '/api/auth/after-logout/': afterLogoutHandler,
    });
    const browser = userEvent.setup();

    renderApp('/profile');

    expect(await screen.findByRole('heading', { name: 'Аккаунт' })).toBeInTheDocument();
    expect(screen.getByText(user.email)).toBeInTheDocument();
    await browser.click(screen.getByRole('link', { name: 'Сессия' }));
    await browser.click(screen.getByRole('button', { name: 'Выйти' }));
    const settings = screen.getByRole('region', { name: 'Управление сессией' });
    expect(await within(settings).findByRole('alert')).toHaveTextContent('Сервер не подтвердил выход');
    await browser.click(screen.getByRole('link', { name: 'Личные данные' }));
    expect(screen.getByText(user.email)).toBeInTheDocument();
    await browser.click(screen.getByRole('link', { name: 'Сессия' }));

    await browser.click(screen.getByRole('button', { name: 'Выйти' }));
    expect(logoutHandler).toHaveBeenCalledTimes(2);
    expect(await screen.findByRole('heading', { name: 'Войти' })).toBeInTheDocument();
    expect(screen.queryByText(user.email)).not.toBeInTheDocument();
    await authorizedRequest('/after-logout/');
    expect(afterLogoutHandler.mock.calls[0][0].headers).not.toHaveProperty('Authorization');
    expect(logoutHandler).toHaveBeenCalledWith(expect.objectContaining({
      method: 'POST',
      credentials: 'include',
    }));
  });

  it('перенаправляет публичный корневой маршрут на /hub без старого интерфейса', async () => {
    renderApp('/', false);

    expect(await screen.findByRole('heading', { name: 'Хаб' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Перейти в хаб' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Войти в аккаунт' })).not.toBeInTheDocument();
  });

  it('заменяет / в истории при перенаправлении на /hub', async () => {
    const router = createMemoryRouter([
      { path: '*', element: <App /> },
      { path: '/before', element: <h1>Предыдущая страница</h1> },
    ], {
      initialEntries: ['/before', '/'],
      initialIndex: 1,
    });
    render(<RouterProvider router={router} />);

    expect(await screen.findByRole('heading', { name: 'Хаб' }))
      .toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/hub');

    await act(() => router.navigate(-1));
    expect(await screen.findByRole('heading', { name: 'Предыдущая страница' }))
      .toBeInTheDocument();
  });

  it('перенаправляет неизвестный адрес на публичный хаб', async () => {
    renderApp('/missing-page', false);

    expect(await screen.findByRole('heading', { name: 'Хаб' })).toBeInTheDocument();
  });

  it('сохраняет выбор темы и выделяет открытый раздел', async () => {
    const browser = userEvent.setup();
    const storage = { setItem: vi.fn() };
    vi.stubGlobal('localStorage', storage);
    renderApp('/hub', false);
    const toggle = screen.getByRole('button', { name: 'Светлая тема' });
    expect(toggle.textContent).toBe('');
    expect(toggle.querySelector('svg')).toBeInTheDocument();
    await browser.click(toggle);
    expect(document.documentElement.dataset.palette).toBe('sage');
    expect(storage.setItem).toHaveBeenCalledWith('openpage.stroke-final-theme', 'sage');
    expect(screen.getByRole('link', { name: 'Хаб' })).toHaveAttribute('aria-current', 'page');
    await browser.click(screen.getByRole('button', { name: 'Тёмная тема' }));
    expect(document.documentElement.dataset.palette).toBe('graphite');
    delete document.documentElement.dataset.palette;
  });

  it('оставляет /hub публичным', () => {
    renderApp('/hub', false);

    expect(screen.getByRole('heading', { name: 'Хаб' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'ОпенПейч, хаб' })).toHaveAttribute('href', '/');
    expect(screen.getByRole('link', { name: 'Хаб' })).toHaveAttribute('href', '/hub');
    expect(screen.getByRole('link', { name: 'Новый проект' })).toHaveAttribute('href', '/projects/new');
    expect(within(screen.getByRole('region', { name: 'Хаб' })).getByRole('link', { name: 'Мои проекты' })).toHaveAttribute('href', '/projects');
  });

  it.each(['/projects', '/projects/new'])('защищает маршрут %s', async (path) => {
    const fetchMock = mockApi({ '/api/auth/refresh/': anonymousRefresh });
    renderApp(path);

    expect(await screen.findByRole('heading', { name: 'Войти' })).toBeInTheDocument();
    expect(fetchMock.mock.calls.map(([url]) => url)).not.toContain('/api/projects/');
  });

  it('открывает Базу знаний из каталога сервисов', async () => {
    const emptyPage = {
      count: 0,
      next: null,
      previous: null,
      results: [],
    };
    const fetchMock = mockApi({
      '/api/auth/refresh/': () => Promise.resolve(jsonResponse(session)),
      '/api/knowledge/books/': () => Promise.resolve(jsonResponse(emptyPage)),
      '/api/knowledge/library/': () => Promise.resolve(jsonResponse(emptyPage)),
      '/api/knowledge/profile/': () => Promise.resolve(jsonResponse({ detail: 'Не найдено' }, 404)),
    });
    const browser = userEvent.setup();
    renderApp('/hub');

    const catalog = screen.getByRole('region', { name: 'Сервисы' });
    expect(within(catalog).getAllByRole('link')).toHaveLength(3);
    expect(within(catalog).getByRole('link', { name: 'Моя библиотека' })).toHaveAttribute('href', '/knowledge/library');
    expect(within(catalog).getByRole('link', { name: 'Статьи' })).toHaveAttribute('href', '/knowledge?tab=articles');
    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        '/api/auth/refresh/',
        expect.anything(),
      );
    });
    await browser.click(within(catalog).getByRole('link', { name: 'Книги' }));

    expect(await screen.findByRole('heading', { name: 'База знаний' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Книги' })).toHaveAttribute('aria-selected', 'true');
  });

  it('открывает анонимному читателю публичную Базу знаний', async () => {
    const emptyPage = {
      count: 0,
      next: null,
      previous: null,
      results: [],
    };
    const fetchMock = mockApi({
      '/api/auth/refresh/': anonymousRefresh,
      '/api/knowledge/books/': () => Promise.resolve(jsonResponse(emptyPage)),
    });

    renderApp('/knowledge');

    expect(await screen.findByRole('heading', { name: 'База знаний' })).toBeInTheDocument();
    expect(await screen.findByRole('heading', { name: 'Публичные книги' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Войти' })).not.toBeInTheDocument();

    const requestedPaths = fetchMock.mock.calls.map(([path]) => path);
    expect(requestedPaths).toContain('/api/knowledge/books/');
    expect(requestedPaths).not.toContain('/api/knowledge/library/');
    expect(requestedPaths).not.toContain('/api/knowledge/profile/');
  });

  it('оставляет reader route доступным анонимному пользователю', async () => {
    mockApi({
      '/api/auth/refresh/': anonymousRefresh,
    });

    renderApp('/knowledge/books/7da55fa2-b522-4c4c-95fe-18d1c8111480/read');

    expect(await screen.findByRole('heading', { name: 'Публичная читалка' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Войти' })).not.toBeInTheDocument();
  });

  it('оставляет public article route доступным анонимному пользователю', async () => {
    const articleId = 'eb56e24a-6c4c-4dbf-903c-768df56e1ed4';
    mockApi({
      '/api/auth/refresh/': anonymousRefresh,
      [`/api/knowledge/articles/${articleId}/`]: () => Promise.resolve(jsonResponse({
        id: articleId,
        title: 'Публичная статья',
        body: '# Содержимое',
        visibility: 'public',
        author: null,
        can_edit: false,
        created_at: '2026-09-08T12:00:00Z',
        updated_at: '2026-09-08T12:00:00Z',
      })),
    });

    renderApp(`/knowledge/articles/${articleId}`);

    expect(await screen.findByRole('heading', { name: 'Публичная статья' }))
      .toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Содержимое' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Войти' })).not.toBeInTheDocument();
  });

  it('защищает route нового article editor авторизацией', async () => {
    mockApi({ '/api/auth/refresh/': anonymousRefresh });

    renderApp('/knowledge/articles/new');

    expect(await screen.findByRole('heading', { name: 'Войти' })).toBeInTheDocument();
  });

  it('защищает библиотеку и возвращает в неё после входа', async () => {
    const emptyPage = { count: 0, next: null, previous: null, results: [] };
    mockApi({
      '/api/auth/refresh/': anonymousRefresh,
      '/api/auth/login/': () => Promise.resolve(jsonResponse(session)),
      '/api/knowledge/library/': () => Promise.resolve(jsonResponse(emptyPage)),
    });
    const browser = userEvent.setup();

    renderApp('/knowledge/library');
    await screen.findByRole('heading', { name: 'Войти' });
    await fillLoginForm(browser);

    expect(await screen.findByRole('heading', { name: 'Моя библиотека' }))
      .toBeInTheDocument();
    expect(await screen.findByRole('heading', {
      name: 'В вашей библиотеке пока нет книг.',
    })).toBeInTheDocument();
  });

  it('оставляет public author route доступным анонимному пользователю', async () => {
    const publicId = '9a7c27e5-c9d4-428f-bc28-7ebaf83088cf';
    const fetchMock = mockApi({
      '/api/auth/refresh/': anonymousRefresh,
      [`/api/knowledge/authors/${publicId}/`]: () => Promise.resolve(jsonResponse({
        id: publicId,
        display_name: 'Публичный автор',
        bio: '',
        avatar_url: null,
      })),
      [`/api/knowledge/authors/${publicId}/books/`]: () => Promise.resolve(jsonResponse({
        count: 0,
        next: null,
        previous: null,
        results: [],
      })),
      [`/api/knowledge/authors/${publicId}/articles/`]: () => Promise.resolve(jsonResponse({
        count: 0,
        next: null,
        previous: null,
        results: [],
      })),
    });

    renderApp(`/knowledge/authors/${publicId}`);

    expect(await screen.findByRole('heading', { name: 'Публичный автор' }))
      .toBeInTheDocument();
    expect(screen.getByRole('heading', {
      name: 'У автора пока нет публичных книг.',
    })).toBeInTheDocument();
    const requestedPaths = fetchMock.mock.calls.map(([path]) => path);
    expect(requestedPaths).not.toContain('/api/knowledge/profile/');
  });

  it('автоматически входит после подтверждения email', async () => {
    const verifyHandler = vi.fn(() => Promise.resolve(jsonResponse({ detail: 'Email confirmed' })));
    const loginHandler = vi.fn(() => Promise.resolve(jsonResponse(session)));
    mockApi({
      '/api/auth/refresh/': anonymousRefresh,
      '/api/auth/register/': () => Promise.resolve(jsonResponse({ email: user.email }, 201)),
      '/api/auth/verify-email/': verifyHandler,
      '/api/auth/login/': loginHandler,
    });
    const browser = userEvent.setup();

    renderApp('/login');
    await screen.findByRole('heading', { name: 'Войти' });
    await browser.click(screen.getByRole('button', { name: 'Нет аккаунта? Зарегистрироваться' }));
    await browser.type(screen.getByLabelText('Имя'), user.name);
    await browser.type(screen.getByLabelText('Почта'), user.email);
    await browser.type(screen.getByLabelText('Пароль'), 'secret-password');
    await browser.type(screen.getByLabelText('Повторите пароль'), 'secret-password');
    const register = screen.getByRole('button', { name: 'Зарегистрироваться' });
    await browser.click(register);
    expect(await screen.findByLabelText('Код подтверждения')).toHaveFocus();
    await browser.keyboard('{Escape}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(register).toHaveFocus();
    await browser.click(register);

    expect(await screen.findByRole('dialog', { name: 'Проверьте почту' })).toBeInTheDocument();
    await browser.type(screen.getByLabelText('Код подтверждения'), '123456');
    await browser.click(screen.getByRole('button', { name: 'Подтвердить' }));

    expect(await screen.findByRole('heading', { name: 'Хаб' })).toBeInTheDocument();
    expect(verifyHandler).toHaveBeenCalledWith(expect.objectContaining({
      body: JSON.stringify({ email: user.email, code: '123456' }),
    }));
    expect(loginHandler).toHaveBeenCalledWith(expect.objectContaining({
      body: JSON.stringify({ email: user.email, password: 'secret-password' }),
    }));

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });
});
