import { act, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { deferred, jsonResponse } from '../testData.js';
import {
  cleanupPage,
  emptyPage,
  libraryBook,
  libraryItem,
  mockKnowledgeApi,
  page,
  profile,
  publicBook,
  renderPage,
} from './fixtures.jsx';

afterEach(cleanupPage);

describe('KnowledgePage', () => {
  it('оставляет редактирование за страницей книги даже для владельца', async () => {
    const ownPublicBook = {
      ...publicBook,
      id: '0419adef-86ac-42b6-8d85-0437dad1af85',
      title: 'Собственная публичная книга',
      can_edit: true,
    };
    mockKnowledgeApi({
      '/api/knowledge/books/': () => Promise.resolve(
        jsonResponse(page([publicBook, ownPublicBook])),
      ),
    });
    renderPage();

    const ownCard = (await screen.findByRole('heading', {
      name: ownPublicBook.title,
    })).closest('article');
    const foreignCard = screen.getByRole('heading', {
      name: publicBook.title,
    }).closest('article');

    expect(within(ownCard).queryByRole('button', { name: 'Редактировать' }))
      .not.toBeInTheDocument();
    expect(within(foreignCard).queryByRole('button', { name: 'Редактировать' }))
      .not.toBeInTheDocument();

    expect(within(ownCard).getByRole('link', { name: 'Открыть книгу' }))
      .toHaveAttribute('href', `/knowledge/books/${ownPublicBook.id}`);
  });

  it('не загружает личную библиотеку на странице каталога', async () => {
    const editablePublicBook = {
      ...publicBook,
      id: 'a9292673-4026-42b0-bf4c-9f47a5e818f3',
      title: 'Публичная книга владельца в библиотеке',
      can_edit: true,
    };
    const lockedPrivateBook = {
      ...libraryBook,
      id: '41383146-3f9f-4eaa-8a98-a0fc1a12187e',
      title: 'Недоступная приватная книга',
      can_edit: false,
    };
    const fetchMock = mockKnowledgeApi();
    renderPage();

    await screen.findByRole('heading', { name: publicBook.title });
    expect(fetchMock.mock.calls.map(([path]) => path))
      .not.toContain('/api/knowledge/library/');
    expect(screen.queryByText(editablePublicBook.title)).not.toBeInTheDocument();
    expect(screen.queryByText(lockedPrivateBook.title)).not.toBeInTheDocument();
  });

  it('показывает cover, metadata и основные ссылки каталога без описания', async () => {
    mockKnowledgeApi();
    renderPage();

    const catalogCard = (await screen.findByRole('heading', {
      name: publicBook.title,
    })).closest('article');
    expect(within(catalogCard).getByRole('img', {
      name: `Обложка книги «${publicBook.title}»`,
    })).toHaveAttribute('src', publicBook.cover_url);
    expect(within(catalogCard).getByText('Автор каталога · 2024')).toBeInTheDocument();
    expect(within(catalogCard).getByText('Опенпейч Пресс')).toBeInTheDocument();
    expect(within(catalogCard).getByText('RU')).toBeInTheDocument();

    expect(within(catalogCard).queryByText(publicBook.description)).not.toBeInTheDocument();
    expect(within(catalogCard).queryByRole('button', { name: 'Редактировать' }))
      .not.toBeInTheDocument();
    expect(within(catalogCard).getByRole('link', { name: 'Читать' }))
      .toHaveAttribute('href', `/knowledge/books/${publicBook.id}/read`);
    expect(within(catalogCard).getByRole('link', { name: 'Открыть книгу' }))
      .toHaveAttribute('href', `/knowledge/books/${publicBook.id}`);
  });

  it('не рисует пустые optional metadata', async () => {
    const plainBook = {
      ...publicBook,
      language: '',
      year: null,
      publisher: '',
      cover_url: null,
    };
    mockKnowledgeApi({
      '/api/knowledge/books/': () => Promise.resolve(jsonResponse(page([plainBook]))),
    });
    renderPage();

    const card = (await screen.findByRole('heading', {
      name: plainBook.title,
    })).closest('article');
    expect(within(card).getByText(plainBook.author)).toBeInTheDocument();
    expect(card.querySelector('.book-metadata')).toBeNull();
    expect(card).not.toHaveTextContent('null');
    expect(card).not.toHaveTextContent('unknown');
  });

  it('не заменяет новый каталог запоздавшим ответом после смены вкладки', async () => {
    const first = deferred();
    const books = vi.fn()
      .mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce(jsonResponse(page([publicBook])));
    mockKnowledgeApi({ '/api/knowledge/books/': books }, false);
    const browser = userEvent.setup();
    renderPage('anonymous');

    await browser.click(screen.getByRole('tab', { name: 'Статьи' }));
    await browser.click(screen.getByRole('tab', { name: 'Книги' }));
    await screen.findByRole('heading', { name: publicBook.title });

    await act(async () => first.resolve(jsonResponse(emptyPage)));
    expect(screen.getByRole('heading', { name: publicBook.title })).toBeInTheDocument();
  });

  it('показывает профиль только в статьях, оставляя автору загрузку в каталоге книг', async () => {
    const browser = userEvent.setup();
    const fetchMock = mockKnowledgeApi();

    renderPage();

    expect(await screen.findByRole('heading', { name: publicBook.title })).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'Загрузить книгу' })).toBeInTheDocument();
    expect(screen.queryByText(profile.bio)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Редактировать профиль' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Добавить в библиотеку' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Моя библиотека' }))
      .toHaveAttribute('href', '/knowledge/library');
    expect(screen.getByRole('link', { name: 'Читать' })).toHaveAttribute(
      'href',
      `/knowledge/books/${publicBook.id}/read`,
    );

    await browser.click(screen.getByRole('tab', { name: 'Статьи' }));
    expect(screen.getByRole('heading', { name: profile.display_name })).toBeInTheDocument();
    expect(screen.getByText(profile.bio)).toBeInTheDocument();
    expect(screen.getByRole('img', {
      name: `Аватар автора ${profile.display_name}`,
    })).toHaveAttribute('src', profile.avatar_url);
    expect(screen.getByRole('button', { name: 'Редактировать профиль' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Удалить аватар' })).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Моя библиотека' }))
      .toHaveAttribute('href', '/knowledge/library');
    expect(screen.getByRole('link', { name: 'Открыть публичный профиль' }))
      .toHaveAttribute('href', `/knowledge/authors/${profile.id}`);
    expect(screen.getByRole('button', { name: 'Загрузить книгу' })).toBeInTheDocument();

    await browser.click(screen.getByRole('tab', { name: 'Книги' }));
    expect(await screen.findByRole('heading', { name: publicBook.title })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: profile.display_name })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Открыть публичный профиль' })).not.toBeInTheDocument();

    expect(fetchMock).toHaveBeenCalledWith(
      '/api/knowledge/books/',
      expect.objectContaining({
        credentials: 'include',
        headers: expect.objectContaining({ Authorization: 'Bearer knowledge-token' }),
      }),
    );

    expect(fetchMock).toHaveBeenCalledWith('/api/knowledge/profile/', expect.objectContaining({
      credentials: 'include',
      headers: expect.objectContaining({ Authorization: 'Bearer knowledge-token' }),
    }));
    expect(fetchMock.mock.calls.map(([path]) => path))
      .not.toContain('/api/knowledge/library/');
  });

  it('показывает anonymous пользователю только публичный каталог', async () => {
    const fetchMock = mockKnowledgeApi({}, false);

    renderPage('anonymous');

    expect(await screen.findByRole('heading', { name: publicBook.title })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Публичный каталог' })).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Войти, чтобы добавить' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Читать' })).toHaveAttribute(
      'href',
      `/knowledge/books/${publicBook.id}/read`,
    );
    expect(screen.queryByRole('button', { name: 'Стать автором' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Добавить в библиотеку' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Загрузить книгу' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Редактировать' })).not.toBeInTheDocument();

    const requestedPaths = fetchMock.mock.calls.map(([path]) => path);
    expect(requestedPaths).toEqual(['/api/knowledge/books/']);
    expect(fetchMock.mock.calls[0][1].headers).toBeUndefined();
  });

  it('берёт статус книги в библиотеке из каталога', async () => {
    mockKnowledgeApi({
      '/api/knowledge/books/': () => Promise.resolve(jsonResponse(page([
        { ...publicBook, is_in_library: true },
      ]))),
    });

    renderPage();

    expect(await screen.findByRole('button', { name: 'В библиотеке' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Добавить в библиотеку' })).not.toBeInTheDocument();
  });

  it.each([200, 201])('считает add response %s успешным и локально обновляет карточку', async (responseStatus) => {
    const addedEntry = {
      ...libraryItem,
      id: 25,
      book: publicBook,
      reading_percentage: '0.00',
    };
    const addPath = `/api/knowledge/library/${publicBook.id}/`;
    const addHandler = vi.fn(() => Promise.resolve(jsonResponse(addedEntry, responseStatus)));
    const fetchMock = mockKnowledgeApi({ [addPath]: addHandler });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Добавить в библиотеку' }));

    expect(await screen.findByRole('button', { name: 'В библиотеке' })).toBeDisabled();
    expect(screen.getByRole('heading', { name: publicBook.title })).toBeInTheDocument();
    expect(addHandler).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledWith(addPath, expect.objectContaining({
      method: 'POST',
      headers: expect.objectContaining({ Authorization: 'Bearer knowledge-token' }),
    }));
  });

  it('оставляет каталог рабочим при ошибке добавления', async () => {
    const addPath = `/api/knowledge/library/${publicBook.id}/`;
    mockKnowledgeApi({
      [addPath]: () => Promise.resolve(jsonResponse({ detail: 'Ошибка добавления' }, 500)),
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Добавить в библиотеку' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Не удалось добавить книгу. Попробуйте ещё раз.',
    );
    expect(screen.getByRole('heading', { name: publicBook.title })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Добавить в библиотеку' })).toBeEnabled();
  });

  it('скрывает загрузку профиля до перехода к статьям', async () => {
    const browser = userEvent.setup();
    const pendingRequest = new Promise(() => {});
    mockKnowledgeApi({
      '/api/knowledge/books/': () => pendingRequest,
      '/api/knowledge/library/': () => pendingRequest,
      '/api/knowledge/profile/': () => pendingRequest,
    });

    renderPage();

    expect(screen.getByRole('status', { name: 'Загружаем публичные книги…' })).toBeInTheDocument();
    expect(screen.queryByText('Загружаем профиль…')).not.toBeInTheDocument();
    await browser.click(screen.getByRole('tab', { name: 'Статьи' }));
    expect(screen.getByText('Загружаем профиль…')).toBeInTheDocument();
  });

  it('переключает страницы каталога', async () => {
    const catalogSecondBook = {
      ...publicBook,
      id: '711965a3-d329-479e-9758-cf5b8f8d66db',
      title: 'Двадцать первая книга каталога',
    };
    const fetchMock = mockKnowledgeApi({
      '/api/knowledge/books/': () => Promise.resolve(jsonResponse({
        count: 21,
        next: '/api/knowledge/books/?page=2',
        previous: null,
        results: [publicBook],
      })),
      '/api/knowledge/books/?page=2': () => Promise.resolve(jsonResponse({
        count: 21,
        next: null,
        previous: '/api/knowledge/books/',
        results: [catalogSecondBook],
      })),
    });
    const browser = userEvent.setup();
    renderPage();

    const catalogPages = await screen.findByRole('navigation', {
      name: 'Страницы: Публичные книги',
    });
    await browser.click(within(catalogPages).getByRole('button', { name: 'Далее' }));

    expect(await screen.findByRole('heading', {
      name: catalogSecondBook.title,
    })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: catalogSecondBook.title })).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/knowledge/books/?page=2',
      expect.objectContaining({
        headers: expect.objectContaining({ Authorization: 'Bearer knowledge-token' }),
      }),
    );
  });

  it('показывает empty state каталога', async () => {
    mockKnowledgeApi({
      '/api/knowledge/books/': () => Promise.resolve(jsonResponse(emptyPage)),
      '/api/knowledge/library/': () => Promise.resolve(jsonResponse(emptyPage)),
    });

    renderPage();

    expect(await screen.findByRole('heading', { name: 'Публичных книг пока нет.' })).toBeInTheDocument();
  });

  it.each([null, {}, { results: null }, { results: [null] }, { results: [{ title: 'private' }] }])(
    'не пытается отрисовать повреждённый каталог %#', async data => {
      const log = vi.spyOn(console, 'error').mockImplementation(() => {});
      mockKnowledgeApi({ '/api/knowledge/books/': async () => jsonResponse(data) });
      renderPage();
      expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось загрузить каталог.');
      expect(log).toHaveBeenCalledExactlyOnceWith({
        event: 'invalid_api_response', component: 'frontend', section: 'other',
      });
    },
  );

  it('показывает ошибку каталога, если вместо JSON пришла HTML-страница', async () => {
    const log = vi.spyOn(console, 'error').mockImplementation(() => {});
    mockKnowledgeApi({
      '/api/knowledge/books/': () => Promise.resolve(new Response('<html>Ошибка прокси</html>')),
    });

    renderPage();

    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось загрузить каталог.');
    expect(log).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({
      event: 'invalid_api_response', status: 200,
    }));
  });

  it('оставляет загрузку книг доступной автору при ошибке каталога', async () => {
    mockKnowledgeApi({
      '/api/knowledge/books/': () => Promise.resolve(
        jsonResponse({ detail: 'Ошибка каталога' }, 500),
      ),
    });

    renderPage();

    expect(await screen.findByRole('heading', { name: 'Не удалось загрузить каталог.' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Загрузить книгу' })).toBeInTheDocument();
  });
});
