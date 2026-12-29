import { authorizedRequest, invalidResponse, request } from './client.js';

const KNOWLEDGE_URL = '/api/knowledge';

function pageQuery(page) {
  return page && page > 1 ? `?page=${page}` : '';
}

function hasBookMetadata(book) {
  return book != null && typeof book === 'object' && !Array.isArray(book)
    && (book.year == null || typeof book.year === 'string' || Number.isInteger(book.year))
    && [book.title, book.author, book.language, book.publisher, book.description, book.cover]
      .every(value => value == null || typeof value === 'string');
}

function isBook(book) {
  return typeof book?.id === 'string' && typeof book.title === 'string'
    && typeof book.format === 'string' && hasBookMetadata(book);
}

function readBook(book) {
  if (!isBook(book)) throw invalidResponse();
  return book;
}

function isArticle(article) {
  return typeof article?.id === 'string' && typeof article.title === 'string'
    && typeof article.body === 'string'
    && (!article.created_at || Number.isFinite(Date.parse(article.created_at)))
    && (!article.author || typeof article.author.display_name === 'string');
}

async function collection(response, validItem) {
  const data = await response;
  if (!Array.isArray(data?.results) || !data.results.every(validItem)) throw invalidResponse();
  return data;
}

export function getKnowledgeBooks(page, authenticated = false) {
  const path = `${KNOWLEDGE_URL}/books/${pageQuery(page)}`;
  return collection(readerRequest(path, authenticated), isBook);
}

export function getKnowledgeLibrary(page) {
  return collection(authorizedRequest(`${KNOWLEDGE_URL}/library/${pageQuery(page)}`), item => isBook(item?.book));
}

function readProfile(profile) {
  if (typeof profile?.display_name !== 'string'
    || (profile.bio != null && typeof profile.bio !== 'string')
    || (profile.avatar_url != null && typeof profile.avatar_url !== 'string')) throw invalidResponse();
  return profile;
}

export function getKnowledgeProfile() {
  return authorizedRequest(`${KNOWLEDGE_URL}/profile/`).then(readProfile);
}

function knowledgeProfileBody(data) {
  const body = new FormData();
  for (const field of ['display_name', 'bio']) {
    if (Object.hasOwn(data, field)) body.append(field, data[field]);
  }
  if (data.avatar) body.append('avatar', data.avatar);
  return body;
}

export function createKnowledgeProfile(data) {
  return authorizedRequest(`${KNOWLEDGE_URL}/profile/`, {
    method: 'POST',
    body: knowledgeProfileBody(data),
  }).then(readProfile);
}

export function updateKnowledgeProfile(data) {
  return authorizedRequest(`${KNOWLEDGE_URL}/profile/`, {
    method: 'PATCH',
    body: knowledgeProfileBody(data),
  }).then(readProfile);
}

export function deleteKnowledgeProfileAvatar() {
  return authorizedRequest(`${KNOWLEDGE_URL}/profile/avatar/`, {
    method: 'DELETE',
  }).then(readProfile);
}

export function getKnowledgeAuthor(publicId) {
  return request(`${KNOWLEDGE_URL}/authors/${publicId}/`).then(readProfile);
}

export function getKnowledgeAuthorBooks(publicId, page) {
  return collection(request(`${KNOWLEDGE_URL}/authors/${publicId}/books/${pageQuery(page)}`), isBook);
}

export function getKnowledgeArticles(page) {
  return collection(request(`${KNOWLEDGE_URL}/articles/${pageQuery(page)}`), isArticle);
}

export function getMyKnowledgeArticles(page) {
  return collection(authorizedRequest(`${KNOWLEDGE_URL}/articles/mine/${pageQuery(page)}`), isArticle);
}

export function getKnowledgeAuthorArticles(publicId, page) {
  return collection(request(`${KNOWLEDGE_URL}/authors/${publicId}/articles/${pageQuery(page)}`), isArticle);
}

function readerRequest(path, authenticated) {
  return authenticated ? authorizedRequest(path) : request(path);
}

export function getKnowledgeBook(bookId, authenticated = false) {
  return readerRequest(`${KNOWLEDGE_URL}/books/${bookId}/`, authenticated).then(readBook);
}

export async function getKnowledgeBookContent(bookId, authenticated = false) {
  const content = await readerRequest(`${KNOWLEDGE_URL}/books/${bookId}/content/`, authenticated);
  if (typeof content?.url !== 'string' || !content.url.trim()) throw invalidResponse();
  return content;
}

export function getKnowledgeBookProgress(bookId) {
  return authorizedRequest(`${KNOWLEDGE_URL}/books/${bookId}/progress/`);
}

export async function getKnowledgeArticle(articleId, authenticated = false) {
  const article = await readerRequest(`${KNOWLEDGE_URL}/articles/${articleId}/`, authenticated);
  if (!isArticle(article)) throw invalidResponse();
  return article;
}

export function createKnowledgeArticle(data) {
  return authorizedRequest(`${KNOWLEDGE_URL}/articles/`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(data),
  });
}

export function updateKnowledgeArticle(articleId, data) {
  return authorizedRequest(`${KNOWLEDGE_URL}/articles/${articleId}/`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(data),
  });
}

export function deleteKnowledgeArticle(articleId) {
  return authorizedRequest(`${KNOWLEDGE_URL}/articles/${articleId}/`, {
    method: 'DELETE',
  });
}

export function createArticleUploadSession() {
  return authorizedRequest(`${KNOWLEDGE_URL}/articles/upload-sessions/`, {
    method: 'POST',
  });
}

export function uploadArticleSessionImage(sessionId, file) {
  const body = new FormData();
  body.append('image', file);

  return authorizedRequest(
    `${KNOWLEDGE_URL}/articles/upload-sessions/${sessionId}/images/`,
    { method: 'POST', body },
  );
}

export function updateKnowledgeProgress(bookId, data) {
  return authorizedRequest(`${KNOWLEDGE_URL}/library/${bookId}/progress/`, {
    method: 'PATCH',
    // Уже начатый PATCH тоже может застать перезагрузку. Для него нужны метод и заголовок Authorization.
    keepalive: true,
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(data),
  });
}

export function addBookToLibrary(bookId) {
  return authorizedRequest(`${KNOWLEDGE_URL}/library/${bookId}/`, {
    method: 'POST',
  });
}

export function removeBookFromLibrary(bookId) {
  return authorizedRequest(`${KNOWLEDGE_URL}/library/${bookId}/`, {
    method: 'DELETE',
  });
}

export async function previewKnowledgeBook(file) {
  const body = new FormData();
  body.append('file', file);

  const preview = await authorizedRequest(`${KNOWLEDGE_URL}/books/preview/`, {
    method: 'POST',
    body,
  });
  if (!hasBookMetadata(preview)) throw invalidResponse();
  return preview;
}

export function uploadKnowledgeBook(data) {
  const body = new FormData();
  body.append('file', data.file);
  body.append('title', data.title);
  body.append('author', data.author);
  body.append('description', data.description);
  body.append('format', data.format);
  body.append('visibility', data.visibility);
  if (data.visibility === 'public') {
    body.append('publication_basis', data.publication_basis);
    body.append('rights_confirmation', String(data.rights_confirmation));
  }
  for (const field of ['language', 'year', 'publisher']) {
    if (data[field] !== '' && data[field] !== null && data[field] !== undefined) {
      body.append(field, data[field]);
    }
  }
  if (data.cover) body.append('cover', data.cover);

  return authorizedRequest(`${KNOWLEDGE_URL}/books/`, {
    method: 'POST',
    body,
  });
}

export function updateKnowledgeBook(bookId, data) {
  const body = new FormData();
  for (const field of [
    'title',
    'author',
    'description',
    'language',
    'year',
    'publisher',
  ]) {
    if (Object.hasOwn(data, field)) body.append(field, data[field] ?? '');
  }
  if (data.cover) body.append('cover', data.cover);

  return authorizedRequest(`${KNOWLEDGE_URL}/books/${bookId}/`, {
    method: 'PATCH',
    body,
  }).then(readBook);
}

export function deleteKnowledgeBook(bookId) {
  return authorizedRequest(`${KNOWLEDGE_URL}/books/${bookId}/`, {
    method: 'DELETE',
  });
}
