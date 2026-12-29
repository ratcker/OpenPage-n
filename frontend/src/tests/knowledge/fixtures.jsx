import { cleanup, render } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { vi } from 'vitest';

import { clearSession, saveSession } from '../../api/client.js';
import { AuthContext } from '../../auth/useAuth.js';
import { jsonResponse, mockUser } from '../testData.js';
import KnowledgePage from '../../pages/knowledge/KnowledgePage.jsx';

export const emptyPage = {
  count: 0,
  next: null,
  previous: null,
  results: [],
};

export const publicBook = {
  id: '7da55fa2-b522-4c4c-95fe-18d1c8111480',
  title: 'Публичная книга из API',
  author: 'Автор каталога',
  description: 'Описание публичной книги.',
  language: 'ru',
  year: 2024,
  publisher: 'Опенпейч Пресс',
  cover_url: 'https://storage.example.test/public-cover.jpg',
  can_edit: false,
  is_in_library: false,
  format: 'epub',
  visibility: 'public',
  status: 'ready',
  created_at: '2026-08-30T12:00:00Z',
  updated_at: '2026-08-30T12:00:00Z',
};

export const libraryBook = {
  ...publicBook,
  id: '584faf3f-e601-4c31-b078-7cc174a63457',
  title: 'Книга из личной библиотеки',
  author: 'Автор библиотеки',
  format: 'pdf',
  visibility: 'private',
  language: 'en',
  year: 2022,
  publisher: 'Library Press',
  cover_url: null,
  can_edit: true,
  is_in_library: true,
};

export const libraryItem = {
  id: 18,
  book: libraryBook,
  reading_location: { chapter: 'chapter-4' },
  reading_percentage: '37.50',
  added_at: '2026-08-30T13:00:00Z',
  updated_at: '2026-08-30T13:00:00Z',
};

export const profile = {
  id: '9a7c27e5-c9d4-428f-bc28-7ebaf83088cf',
  display_name: 'Анна Кузнецова',
  bio: 'Собираю материалы о дизайне и разработке.',
  avatar_url: 'https://storage.example.test/avatar.png',
};

export function page(results) {
  return {
    count: results.length,
    next: null,
    previous: null,
    results,
  };
}

export function mockKnowledgeApi(overrides = {}, withSession = true) {
  const handlers = {
    '/api/knowledge/books/': () => Promise.resolve(jsonResponse(page([publicBook]))),
    '/api/knowledge/books/preview/': () => Promise.resolve(jsonResponse({})),
    '/api/knowledge/library/': () => Promise.resolve(jsonResponse(page([libraryItem]))),
    '/api/knowledge/profile/': () => Promise.resolve(jsonResponse(profile)),
    '/api/knowledge/articles/': () => Promise.resolve(jsonResponse(emptyPage)),
    '/api/knowledge/articles/mine/': () => Promise.resolve(jsonResponse(emptyPage)),
    ...overrides,
  };
  const fetchMock = vi.fn((url, options) => {
    const handler = handlers[url];
    if (!handler) throw new Error(`Неожиданный запрос: ${url}`);
    return handler(options);
  });

  vi.stubGlobal('fetch', fetchMock);
  if (withSession) saveSession({ access: 'knowledge-token', user: mockUser });
  return fetchMock;
}

export function renderPage(authStatus = 'authenticated', route = '/knowledge') {
  return render(
    <MemoryRouter initialEntries={[route]}>
      <AuthContext.Provider value={{
        status: authStatus,
        user: authStatus === 'authenticated' ? mockUser : null,
      }}>
        <KnowledgePage />
      </AuthContext.Provider>
    </MemoryRouter>,
  );
}

export function cleanupPage() {
  cleanup();
  clearSession();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
}
