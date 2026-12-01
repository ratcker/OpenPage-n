import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { clearSession, saveSession } from '../../api/client.js';
import { jsonResponse, mockSession } from '../../test/testData.js';
import ProjectCreatePage from './ProjectCreatePage.jsx';
import ProjectsPage from './ProjectsPage.jsx';

const project = {
  id: '0812951a-c377-4045-8c09-83595bd5222d',
  name: 'Демо',
  repo_url: 'https://github.com/owner/demo',
  subdomain: 'пример',
  domain: 'xn--e1afmkfd.xn--e1afmkfd.xn--p1ai',
  registration_status: 'registered',
  deletion_status: 'active',
  build_status: 'pending',
};

function mockProjects(get, post = vi.fn()) {
  const fetchMock = vi.fn((url, options) => {
    if (url !== '/api/projects/') throw new Error(`Неожиданный запрос: ${url}`);
    return options.method === 'POST' ? post(options) : get(options);
  });
  vi.stubGlobal('fetch', fetchMock);
  saveSession(mockSession);
  return fetchMock;
}

function renderPage(path = '/projects') {
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/projects" element={<ProjectsPage />} />
        <Route path="/projects/new" element={<ProjectCreatePage />} />
      </Routes>
    </MemoryRouter>,
  );
}

async function fillRequiredFields() {
  fireEvent.change(await screen.findByLabelText('Название проекта'), { target: { value: project.name } });
  fireEvent.change(screen.getByLabelText('URL репозитория'), { target: { value: project.repo_url } });
  fireEvent.change(screen.getByLabelText('Поддомен'), { target: { value: 'ПриМер' } });
  const service = within(screen.getByRole('group', { name: 'Настройки Frontend' }));
  fireEvent.change(service.getByLabelText('Dockerfile'), { target: { value: 'web/Dockerfile' } });
}

afterEach(() => {
  cleanup();
  clearSession();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('Мои проекты', () => {
  it('показывает пустое состояние и открывает отдельную форму', async () => {
    const fetchMock = mockProjects(() => Promise.resolve(jsonResponse([])));
    const browser = userEvent.setup();
    renderPage();

    expect(await screen.findByRole('heading', { name: 'У вас пока нет проектов' }))
      .toBeInTheDocument();
    await browser.click(screen.getByRole('link', { name: 'Создать проект' }));
    expect(await screen.findByRole('form', { name: 'Создание проекта' })).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith('/api/projects/', expect.objectContaining({
      headers: { Authorization: 'Bearer access-token' },
    }));
  });

  it('обновляет статус и показывает Unicode-домен без ссылки на приложение', async () => {
    const get = vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([project])))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([{ ...project, build_status: 'succeeded' }])));
    mockProjects(get);
    const browser = userEvent.setup();
    renderPage();

    expect(await screen.findByText('В очереди')).toBeInTheDocument();
    expect(screen.getByText('пример.пример.рф').closest('a')).toBeNull();
    expect(screen.queryByText(project.domain)).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: project.repo_url })).toHaveAttribute('href', project.repo_url);
    expect(screen.queryByRole('link', { name: 'Создать проект' })).not.toBeInTheDocument();
    await browser.click(screen.getByRole('button', { name: 'Обновить статус' }));
    expect(await screen.findByText('Сборка успешна')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /пример\.пример\.рф/ })).not.toBeInTheDocument();
  });

  it('показывает UUID зарегистрированного проекта и копирует его', async () => {
    mockProjects(() => Promise.resolve(jsonResponse([project])));
    const browser = userEvent.setup();
    const writeText = vi.spyOn(navigator.clipboard, 'writeText');
    renderPage();

    expect(await screen.findByText(project.id)).toBeInTheDocument();
    await browser.click(screen.getByRole('button', { name: 'Копировать UUID' }));
    expect(writeText).toHaveBeenCalledWith(project.id);
    expect(await screen.findByText('UUID скопирован.')).toBeInTheDocument();

    writeText.mockRejectedValueOnce(new Error('Clipboard unavailable'));
    await browser.click(screen.getByRole('button', { name: 'Копировать UUID' }));
    expect(await screen.findByText(/Не удалось скопировать UUID/)).toBeInTheDocument();
    expect(screen.getByText(project.id)).toBeInTheDocument();
  });

  it('автоматически проверяет незавершённую сборку', async () => {
    vi.useFakeTimers();
    const get = vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([project])))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([{ ...project, build_status: 'running' }])));
    mockProjects(get);
    await act(async () => renderPage());
    expect(screen.getByText('В очереди')).toBeInTheDocument();

    await act(async () => vi.advanceTimersByTimeAsync(15000));
    expect(screen.getByText('Выполняется')).toBeInTheDocument();
    expect(get).toHaveBeenCalledTimes(2);
  });

  it('отслеживает удаление, скрывает сборку и открывает форму после завершения', async () => {
    vi.useFakeTimers();
    const deleting = { ...project, deletion_status: 'deleting', build_status: 'succeeded' };
    const deleted = { ...project, deletion_status: 'deleted', build_status: 'running' };
    const get = vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([project])))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([deleting])))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([deleting])))
      .mockImplementation(() => Promise.resolve(jsonResponse([deleted])));
    mockProjects(get);
    await act(async () => renderPage());
    expect(screen.getByText('В очереди')).toBeInTheDocument();

    await act(async () => vi.advanceTimersByTimeAsync(15000));
    expect(screen.getByText('Проект удаляется')).toBeInTheDocument();
    expect(screen.queryByText('Сборка')).not.toBeInTheDocument();
    expect(screen.queryByText('Сборка успешна')).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Создать проект' })).not.toBeInTheDocument();

    await act(async () => vi.advanceTimersByTimeAsync(15000));
    expect(screen.getByText('Проект удаляется')).toBeInTheDocument();

    await act(async () => vi.advanceTimersByTimeAsync(15000));
    expect(screen.getByText('Проект удалён')).toBeInTheDocument();
    expect(screen.queryByText('Сборка')).not.toBeInTheDocument();
    expect(screen.queryByText('Выполняется')).not.toBeInTheDocument();
    await act(async () => vi.advanceTimersByTimeAsync(30000));
    expect(get).toHaveBeenCalledTimes(4);

    await act(async () => fireEvent.click(screen.getByRole('link', { name: 'Создать проект' })));
    expect(screen.getByRole('form', { name: 'Создание проекта' })).toBeInTheDocument();
  });

  it('продолжает проверять удаление после временных ошибок', async () => {
    vi.useFakeTimers();
    const get = vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([{ ...project, deletion_status: 'deleting' }])))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse({}, 503)))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse({}, 503)))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([{ ...project, deletion_status: 'deleted' }])));
    mockProjects(get);
    await act(async () => renderPage());

    for (let attempt = 0; attempt < 2; attempt += 1) {
      await act(async () => vi.advanceTimersByTimeAsync(15000));
      expect(screen.getByRole('alert')).toHaveTextContent('Не удалось обновить статус');
      expect(screen.getByText('Проект удаляется')).toBeInTheDocument();
      expect(screen.queryByRole('link', { name: 'Создать проект' })).not.toBeInTheDocument();
    }
    await act(async () => vi.advanceTimersByTimeAsync(15000));
    expect(screen.getByText('Проект удалён')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it('показывает ошибку загрузки и позволяет повторить запрос', async () => {
    mockProjects(vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse({}, 503)))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([{ ...project, build_status: null }]))));
    const browser = userEvent.setup();
    renderPage();

    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось загрузить проекты');
    await browser.click(screen.getByRole('button', { name: 'Повторить' }));
    expect(await screen.findByText('Статус сборки недоступен')).toBeInTheDocument();
  });
});

describe('Создание проекта', () => {
  it.each([
    ['МОЙ-ПРОЕКТ', 'мой-проект'],
    ['Demo', 'demo'],
    ['xn--e1afmkfd', 'пример'],
  ])('показывает адрес для поддомена %s без UUID', async (input, label) => {
    mockProjects(() => Promise.resolve(jsonResponse([])));
    renderPage('/projects/new');

    const subdomain = await screen.findByLabelText('Поддомен');
    fireEvent.change(subdomain, { target: { value: input } });
    expect(screen.getByText(`https://${label}.опенпейч.рф`)).toBeInTheDocument();
    expect(screen.queryByText(/UUID/)).not.toBeInTheDocument();
  });

  it('отправляет только включённые сервисы, шифруемые значения и параметры по контракту API', async () => {
    let finish;
    const post = vi.fn(() => new Promise((resolve) => { finish = resolve; }));
    const get = vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([])))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([project])));
    mockProjects(get, post);
    const storage = vi.spyOn(Storage.prototype, 'setItem');
    const browser = userEvent.setup();
    renderPage('/projects/new');
    await fillRequiredFields();

    expect(screen.getByText('https://пример.опенпейч.рф')).toBeInTheDocument();
    expect(screen.getByText('Адрес проекта')).toBeInTheDocument();
    expect(screen.getByText('openpage')).toBeInTheDocument();
    await browser.click(screen.getByRole('checkbox', { name: 'Frontend' }));
    await browser.click(screen.getByRole('checkbox', { name: 'Backend' }));
    const service = within(screen.getByRole('group', { name: 'Настройки Backend' }));
    fireEvent.change(service.getByLabelText('Dockerfile'), { target: { value: 'api/Dockerfile' } });
    fireEvent.change(service.getByLabelText('Контекст сборки'), { target: { value: 'api' } });
    fireEvent.change(service.getByLabelText('Порт'), { target: { value: '3000' } });
    await browser.click(screen.getByRole('checkbox', { name: 'Включить PostgreSQL' }));
    await browser.click(screen.getByRole('button', { name: 'Добавить переменную' }));
    await browser.click(screen.getByRole('button', { name: 'Добавить переменную' }));
    await browser.click(screen.getByRole('button', { name: 'Убрать (переменная 1)' }));
    fireEvent.change(screen.getByLabelText('Ключ (переменная 1)'), { target: { value: 'APP_MODE' } });
    fireEvent.change(screen.getByLabelText('Значение (переменная 1)'), { target: { value: 'demo' } });
    await browser.click(screen.getByRole('button', { name: 'Добавить секрет' }));
    const secret = screen.getByLabelText('Значение (секрет 1)');
    expect(secret).toHaveAttribute('type', 'password');
    fireEvent.change(screen.getByLabelText('Ключ (секрет 1)'), { target: { value: 'API_TOKEN' } });
    fireEvent.change(secret, { target: { value: 'synthetic-token' } });
    await browser.click(screen.getByRole('button', { name: 'Создать проект' }));
    expect(screen.getByRole('button', { name: 'Регистрируем…' })).toBeDisabled();
    fireEvent.submit(screen.getByRole('form', { name: 'Создание проекта' }));
    expect(post).toHaveBeenCalledTimes(1);
    expect(post.mock.calls[0][0].headers).toEqual({
      Authorization: 'Bearer access-token',
      'Content-Type': 'application/json',
    });
    expect(JSON.parse(post.mock.calls[0][0].body)).toEqual({
      name: project.name,
      repo_url: project.repo_url,
      subdomain: 'ПриМер',
      config: {
        services: { backend: { dockerfile: 'api/Dockerfile', context: 'api', port: 3000 } },
        postgresql: { enabled: true },
        env: { APP_MODE: 'demo' },
        secrets: { API_TOKEN: 'synthetic-token' },
      },
    });
    finish(jsonResponse(project, 201));
    expect(await screen.findByRole('heading', { name: 'Мои проекты' })).toBeInTheDocument();
    expect(screen.getByText('Проект зарегистрирован.')).toBeInTheDocument();
    expect(storage).not.toHaveBeenCalled();
  });

  it('останавливает отправку без сервисов и с повторяющимися ключами', async () => {
    const post = vi.fn();
    mockProjects(() => Promise.resolve(jsonResponse([])), post);
    const browser = userEvent.setup();
    renderPage('/projects/new');
    await fillRequiredFields();
    await browser.click(screen.getByRole('checkbox', { name: 'Frontend' }));
    await browser.click(screen.getByRole('button', { name: 'Создать проект' }));
    expect(screen.getByRole('alert')).toHaveTextContent('Включите хотя бы один сервис');
    await browser.click(screen.getByRole('checkbox', { name: 'Frontend' }));
    expect(within(screen.getByRole('group', { name: 'Настройки Frontend' })).getByLabelText('Dockerfile'))
      .toHaveValue('web/Dockerfile');
    await browser.click(screen.getByRole('button', { name: 'Добавить переменную' }));
    await browser.click(screen.getByRole('button', { name: 'Добавить секрет' }));
    fireEvent.change(screen.getByLabelText('Ключ (переменная 1)'), { target: { value: 'DUPLICATE' } });
    fireEvent.change(screen.getByLabelText('Ключ (секрет 1)'), { target: { value: 'DUPLICATE' } });
    await browser.click(screen.getByRole('button', { name: 'Создать проект' }));
    expect(screen.getByRole('alert')).toHaveTextContent('должны быть уникальными');
    expect(post).not.toHaveBeenCalled();
  });

  it('привязывает ошибки API и конфликт к полям формы', async () => {
    const post = vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse({ repo_url: ['Нужен публичный HTTPS-адрес.'] }, 400)))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse({ code: 'subdomain_conflict' }, 409)));
    mockProjects(() => Promise.resolve(jsonResponse([])), post);
    const browser = userEvent.setup();
    renderPage('/projects/new');
    await fillRequiredFields();
    await browser.click(screen.getByRole('button', { name: 'Создать проект' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Нужен публичный HTTPS-адрес.');
    expect(screen.getByLabelText('URL репозитория')).toHaveAccessibleDescription('Нужен публичный HTTPS-адрес.');
    await browser.click(screen.getByRole('button', { name: 'Создать проект' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Этот поддомен уже занят.');
    expect(screen.getByLabelText('Поддомен')).toHaveAccessibleDescription('Этот поддомен уже занят.');
  });

  it('возвращает в список после 503 с сохранённым проектом', async () => {
    const saved = { ...project, registration_status: 'failed', build_status: null };
    const get = vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([])))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([saved])));
    const post = () => Promise.resolve(jsonResponse({ code: 'engine_registration_failed', project: saved }, 503));
    mockProjects(get, post);
    const browser = userEvent.setup();
    renderPage('/projects/new');
    await fillRequiredFields();
    await browser.click(screen.getByRole('button', { name: 'Создать проект' }));

    expect(await screen.findByText('Проект сохранён. Engine не подтвердил регистрацию.')).toBeInTheDocument();
    expect(await screen.findByText('Ошибка регистрации')).toBeInTheDocument();
    expect(screen.queryByText(saved.id)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Копировать UUID' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Создать проект' })).not.toBeInTheDocument();
  });

  it('оставляет форму доступной после 503 без сохранённого проекта', async () => {
    const post = () => Promise.resolve(jsonResponse({
      code: 'encryption_unavailable', detail: 'Не удалось зашифровать секреты проекта.', project: null,
    }, 503));
    mockProjects(() => Promise.resolve(jsonResponse([])), post);
    const browser = userEvent.setup();
    renderPage('/projects/new');
    await fillRequiredFields();
    await browser.click(screen.getByRole('button', { name: 'Создать проект' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось зашифровать секреты проекта.');
    expect(screen.getByLabelText('Название проекта')).toHaveValue('Демо');
    expect(screen.getByRole('button', { name: 'Создать проект' })).toBeEnabled();
  });

  it.each(['active', 'deleting'])('блокирует прямой переход к форме в состоянии %s', async (deletionStatus) => {
    mockProjects(() => Promise.resolve(jsonResponse([{ ...project, deletion_status: deletionStatus }])));
    renderPage('/projects/new');
    expect(await screen.findByText('У вас уже есть проект. На аккаунт доступен один проект.')).toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Создание проекта' })).not.toBeInTheDocument();
  });

  it('открывает форму по прямой ссылке после удаления проекта', async () => {
    mockProjects(() => Promise.resolve(jsonResponse([{ ...project, deletion_status: 'deleted' }])));
    renderPage('/projects/new');
    expect(await screen.findByRole('form', { name: 'Создание проекта' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Создать проект' })).toBeEnabled();
  });

  it('возвращает в список при конфликте лимита во время отправки', async () => {
    const get = vi.fn()
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([])))
      .mockImplementationOnce(() => Promise.resolve(jsonResponse([project])));
    const post = () => Promise.resolve(jsonResponse({ code: 'project_limit' }, 409));
    mockProjects(get, post);
    const browser = userEvent.setup();
    renderPage('/projects/new');
    await fillRequiredFields();
    await browser.click(screen.getByRole('button', { name: 'Создать проект' }));

    expect(await screen.findByText('У вас уже есть проект. На аккаунт доступен один проект.')).toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Создание проекта' })).not.toBeInTheDocument();
  });
});
