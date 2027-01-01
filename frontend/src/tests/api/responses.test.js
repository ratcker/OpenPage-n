import { afterEach, expect, it, vi } from 'vitest';

import { register } from '../../api/auth.js';
import {
  getKnowledgeArticles,
  getKnowledgeAuthor,
  getKnowledgeBook,
  getKnowledgeBookContent,
  getKnowledgeLibrary,
  getKnowledgeProfile,
  previewKnowledgeBook,
  updateKnowledgeBook,
} from '../../api/knowledge.js';
import { getProjects } from '../../api/projects.js';
import { jsonResponse } from '../testData.js';

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it.each([
  ['регистрация', () => register({}), { email: {} }],
  ['проекты', getProjects, [null]],
  ['сервисы проекта', getProjects, [{
    id: 'id', name: 'private', postgresql_enabled: false,
    services: { bot: { id: 'id', port: null, dockerfile: 'Dockerfile', context: '.', database_access: false, routes: [{}] } },
  }]],
  ['библиотека', getKnowledgeLibrary, { results: [{ book: null }] }],
  ['статьи', getKnowledgeArticles, { results: [{ id: 'id', title: 'private', body: [] }] }],
  ['профиль', getKnowledgeProfile, { display_name: 'private', bio: {} }],
  ['автор', () => getKnowledgeAuthor('id'), null],
  ['книга', () => getKnowledgeBook('id'), { id: 'id', title: 'private', format: {} }],
  ['изменение книги', () => updateKnowledgeBook('id', {}), null],
  ['предпросмотр EPUB', () => previewKnowledgeBook(new File([], 'book.epub')), null],
  ['файл', () => getKnowledgeBookContent('id'), { url: ['private'] }],
])('%s — отклоняет неожиданный JSON без записи содержимого в журнал', async (_, load, data) => {
  const log = vi.spyOn(console, 'error').mockImplementation(() => {});
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(data)));

  await expect(load()).rejects.toThrow('Сервер вернул некорректный ответ.');
  expect(log).toHaveBeenCalledExactlyOnceWith({
    component: 'frontend', section: 'other', event: 'invalid_api_response',
  });
});
