import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { jsonResponse } from '../testData.js';
import {
  cleanupPage,
  mockKnowledgeApi,
  page,
  profile,
  publicBook,
  renderPage,
} from './fixtures.jsx';

const publicArticle = {
  id: 'eb56e24a-6c4c-4dbf-903c-768df56e1ed4',
  title: 'Статья из API',
  body: '# Полный заголовок\n\nКороткий **фрагмент** статьи.',
  visibility: 'public',
  author: profile,
  can_edit: false,
  created_at: '2026-09-08T12:00:00Z',
  updated_at: '2026-09-08T12:00:00Z',
};

afterEach(cleanupPage);

describe('ArticlesView', () => {
  it('загружает public articles и переключает их страницы независимо от книг', async () => {
    const secondArticle = {
      ...publicArticle,
      id: '2472e136-d016-472a-95bc-0e0bff970cc7',
      title: 'Вторая страница статей',
    };
    const firstPath = '/api/knowledge/articles/';
    const secondPath = '/api/knowledge/articles/?page=2';
    const fetchMock = mockKnowledgeApi({
      [firstPath]: () => Promise.resolve(jsonResponse({
        ...page([publicArticle]),
        count: 2,
        next: `https://example.test${secondPath}`,
      })),
      [secondPath]: () => Promise.resolve(jsonResponse({
        ...page([secondArticle]),
        count: 2,
        previous: `https://example.test${firstPath}`,
      })),
    });
    const browser = userEvent.setup();
    renderPage();

    await screen.findByRole('heading', { name: publicBook.title });
    await browser.click(screen.getByRole('tab', { name: 'Статьи' }));

    expect(await screen.findByRole('heading', { name: publicArticle.title })).toBeInTheDocument();
    expect(screen.getByText('Полный заголовок Короткий фрагмент статьи.'))
      .toBeInTheDocument();
    expect(screen.getByRole('link', { name: profile.display_name })).toHaveAttribute(
      'href',
      `/knowledge/authors/${profile.id}`,
    );
    expect(screen.getByRole('link', { name: `Читать «${publicArticle.title}»` }))
      .toHaveAttribute('href', `/knowledge/articles/${publicArticle.id}`);
    expect(screen.queryByRole('heading', { name: 'Ваши книги' })).not.toBeInTheDocument();
    const articlesCall = fetchMock.mock.calls.find(([path]) => path === firstPath);
    expect(articlesCall[1].headers).toBeUndefined();

    await browser.click(screen.getByRole('button', { name: 'Далее' }));
    expect(await screen.findByRole('heading', { name: secondArticle.title }))
      .toBeInTheDocument();
    expect(screen.getByText('Страница 2')).toBeInTheDocument();
  });

  it('показывает автору отдельный список своих public и private статей', async () => {
    const privateArticle = {
      ...publicArticle,
      id: 'c80147fc-d76c-462d-b35b-c11282565d64',
      title: 'Личный черновик',
      visibility: 'private',
      can_edit: true,
    };
    const fetchMock = mockKnowledgeApi({
      '/api/knowledge/articles/': () => Promise.resolve(
        jsonResponse(page([publicArticle])),
      ),
      '/api/knowledge/articles/mine/': () => Promise.resolve(
        jsonResponse(page([privateArticle])),
      ),
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('tab', { name: 'Статьи' }));

    const personal = await screen.findByRole('region', { name: 'Ваши статьи' });
    const catalog = screen.getByRole('region', { name: 'Все статьи' });
    expect(within(personal).getByRole('heading', { name: privateArticle.title }))
      .toBeInTheDocument();
    expect(within(personal).getByText('Приватная')).toBeInTheDocument();
    expect(within(catalog).queryByRole('heading', { name: privateArticle.title }))
      .not.toBeInTheDocument();
    expect(within(catalog).getByRole('heading', { name: publicArticle.title }))
      .toBeInTheDocument();

    const mineCall = fetchMock.mock.calls.find(
      ([path]) => path === '/api/knowledge/articles/mine/',
    );
    expect(mineCall[1].headers).toEqual(expect.objectContaining({
      Authorization: 'Bearer knowledge-token',
    }));
  });

  it('переключает страницы личных и публичных статей независимо', async () => {
    const secondMineArticle = {
      ...publicArticle,
      id: 'e55b9a7c-1941-43f7-9016-5333077d36bd',
      title: 'Вторая личная статья',
      can_edit: true,
    };
    const secondPublicArticle = {
      ...publicArticle,
      id: 'd68634e8-412b-4fc9-8073-89566e359041',
      title: 'Вторая публичная статья',
    };
    const publicSecondPage = vi.fn(() => Promise.resolve(
      jsonResponse({ ...page([secondPublicArticle]), previous: '/api/knowledge/articles/' }),
    ));
    const mineSecondPage = vi.fn(() => Promise.resolve(jsonResponse({
      ...page([secondMineArticle]),
      previous: '/api/knowledge/articles/mine/',
    })));
    mockKnowledgeApi({
      '/api/knowledge/articles/': () => Promise.resolve(jsonResponse({
        ...page([publicArticle]),
        next: '/api/knowledge/articles/?page=2',
      })),
      '/api/knowledge/articles/?page=2': publicSecondPage,
      '/api/knowledge/articles/mine/': () => Promise.resolve(jsonResponse({
        ...page([{ ...publicArticle, can_edit: true }]),
        next: '/api/knowledge/articles/mine/?page=2',
      })),
      '/api/knowledge/articles/mine/?page=2': mineSecondPage,
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('tab', { name: 'Статьи' }));
    const personal = await screen.findByRole('region', { name: 'Ваши статьи' });
    const catalog = screen.getByRole('region', { name: 'Все статьи' });

    await browser.click(within(personal).getByRole('button', { name: 'Далее' }));
    expect(await within(personal).findByRole('heading', {
      name: secondMineArticle.title,
    })).toBeInTheDocument();
    expect(within(catalog).getByRole('heading', { name: publicArticle.title }))
      .toBeInTheDocument();
    expect(publicSecondPage).not.toHaveBeenCalled();

    await browser.click(within(catalog).getByRole('button', { name: 'Далее' }));
    expect(await within(catalog).findByRole('heading', {
      name: secondPublicArticle.title,
    })).toBeInTheDocument();
    expect(mineSecondPage).toHaveBeenCalledTimes(1);
  });

  it('показывает независимые empty и error states личных статей', async () => {
    mockKnowledgeApi();
    const browser = userEvent.setup();
    const emptyPageView = renderPage();
    await browser.click(await screen.findByRole('tab', { name: 'Статьи' }));

    const personal = await screen.findByRole('region', { name: 'Ваши статьи' });
    expect(within(personal).getByRole('heading', { name: 'У вас пока нет статей.' }))
      .toBeInTheDocument();

    emptyPageView.unmount();
    mockKnowledgeApi({
      '/api/knowledge/articles/': () => Promise.resolve(
        jsonResponse(page([publicArticle])),
      ),
      '/api/knowledge/articles/mine/': () => Promise.resolve(
        jsonResponse({ detail: 'Ошибка' }, 500),
      ),
    });
    renderPage();
    await browser.click(await screen.findByRole('tab', { name: 'Статьи' }));

    expect(await screen.findByRole('heading', {
      name: 'Не удалось загрузить ваши статьи.',
    })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: publicArticle.title }))
      .toBeInTheDocument();
  });

  it('показывает создание статьи только при существующем KnowledgeProfile', async () => {
    mockKnowledgeApi();
    const browser = userEvent.setup();
    const authorPage = renderPage();
    await browser.click(await screen.findByRole('tab', { name: 'Статьи' }));

    expect(await screen.findByRole('link', { name: 'Написать статью' })).toHaveAttribute(
      'href',
      '/knowledge/articles/new',
    );

    authorPage.unmount();
    const readerFetchMock = mockKnowledgeApi({
      '/api/knowledge/profile/': () => Promise.resolve(
        jsonResponse({ detail: 'Не найдено' }, 404),
      ),
    });
    renderPage();
    await browser.click(await screen.findByRole('tab', { name: 'Статьи' }));
    await screen.findByRole('heading', { name: 'Публичных статей пока нет.' });
    expect(screen.queryByRole('link', { name: 'Написать статью' })).not.toBeInTheDocument();
    const paths = readerFetchMock.mock.calls.map(([path]) => path);
    expect(paths).not.toContain('/api/knowledge/articles/mine/');
  });

  it('открывает прямую ссылку на статьи и переключает разделы с клавиатуры', async () => {
    const fetchMock = mockKnowledgeApi({}, false);
    const browser = userEvent.setup();
    renderPage('anonymous', '/knowledge?tab=articles');
    const articles = screen.getByRole('tab', { name: 'Статьи', selected: true });
    expect(screen.getByRole('tabpanel', { name: 'Статьи' })).toBeInTheDocument();
    expect(fetchMock.mock.calls.map(([url]) => url)).not.toContain('/api/knowledge/books/');
    articles.focus();
    await browser.keyboard('{ArrowLeft}');
    expect(screen.getByRole('tab', { name: 'Книги', selected: true })).toHaveFocus();
    expect(await screen.findByRole('heading', { name: publicBook.title })).toBeInTheDocument();
  });

  it('анонимно загружает public articles без profile/library и create action', async () => {
    const articlesHandler = vi.fn(() => Promise.resolve(
      jsonResponse(page([publicArticle])),
    ));
    const fetchMock = mockKnowledgeApi({
      '/api/knowledge/articles/': articlesHandler,
    }, false);
    const browser = userEvent.setup();
    renderPage('anonymous');

    await browser.click(await screen.findByRole('tab', { name: 'Статьи' }));

    expect(await screen.findByRole('heading', { name: publicArticle.title })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Написать статью' })).not.toBeInTheDocument();
    expect(articlesHandler).toHaveBeenCalledTimes(1);
    const paths = fetchMock.mock.calls.map(([path]) => path);
    expect(paths).not.toContain('/api/knowledge/profile/');
    expect(paths).not.toContain('/api/knowledge/library/');
    expect(paths).not.toContain('/api/knowledge/articles/mine/');
  });

  it('показывает articles error, не ломая переключатель разделов', async () => {
    mockKnowledgeApi({
      '/api/knowledge/articles/': () => Promise.resolve(
        jsonResponse({ detail: 'Ошибка статей' }, 500),
      ),
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('tab', { name: 'Статьи' }));

    expect(await screen.findByRole('heading', { name: 'Не удалось загрузить статьи.' }))
      .toBeInTheDocument();
    await browser.click(screen.getByRole('tab', { name: 'Книги' }));
    expect(screen.getByRole('heading', { name: publicBook.title })).toBeInTheDocument();
  });
});
