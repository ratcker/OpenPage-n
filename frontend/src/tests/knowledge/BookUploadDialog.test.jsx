import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { deferred, jsonResponse } from '../testData.js';
import {
  cleanupPage,
  libraryBook,
  mockKnowledgeApi,
  page,
  publicBook,
  renderPage,
} from './fixtures.jsx';

async function fillUploadForm(browser, changes = {}) {
  const values = {
    file: new File(['book-content'], 'book.epub', { type: 'application/epub+zip' }),
    title: 'Новая книга',
    author: 'Новый автор',
    description: 'Новое описание',
    format: 'epub',
    visibility: 'private',
    language: 'de',
    year: '2021',
    publisher: 'Новое издательство',
    ...changes,
  };

  await browser.upload(screen.getByLabelText('Файл'), values.file);
  await browser.type(screen.getByLabelText('Название'), values.title);
  await browser.type(screen.getByLabelText('Автор'), values.author);
  await browser.type(screen.getByLabelText('Описание'), values.description);
  await browser.type(screen.getByLabelText('Язык'), values.language);
  await browser.type(screen.getByLabelText('Год'), values.year);
  await browser.type(screen.getByLabelText('Издательство'), values.publisher);
  await browser.selectOptions(screen.getByLabelText('Формат'), values.format);
  await browser.selectOptions(screen.getByLabelText('Видимость'), values.visibility);
  return values;
}

afterEach(cleanupPage);

describe('BookUploadDialog', () => {
  it('удерживает фокус при Tab и Shift+Tab, по Escape возвращает его на кнопку загрузки', async () => {
    mockKnowledgeApi();
    const browser = userEvent.setup();
    renderPage();
    const trigger = await screen.findByRole('button', { name: 'Загрузить книгу' });
    await browser.click(trigger);
    const close = screen.getByRole('button', { name: 'Закрыть' });
    expect(screen.getByLabelText('Файл')).toHaveFocus();
    await browser.tab({ shift: true });
    expect(close).toHaveFocus();
    await browser.tab({ shift: true });
    expect(screen.getByRole('button', { name: 'Загрузить' })).toHaveFocus();
    await browser.tab();
    expect(close).toHaveFocus();
    trigger.focus();
    expect(screen.getByRole('dialog')).toContainElement(document.activeElement);
    await browser.keyboard('{Escape}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(trigger).toHaveFocus();
  });

  it('показывает upload form со всеми полями только автору', async () => {
    mockKnowledgeApi();
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));

    expect(screen.getByRole('dialog', { name: 'Загрузить книгу' })).toBeInTheDocument();
    expect(screen.getByLabelText('Файл')).toHaveAttribute('type', 'file');
    expect(screen.getByLabelText('Название')).toBeInTheDocument();
    expect(screen.getByLabelText('Автор')).toBeInTheDocument();
    expect(screen.getByLabelText('Описание')).toBeInTheDocument();
    expect(screen.getByLabelText('Язык')).toBeInTheDocument();
    expect(screen.getByLabelText('Год')).toHaveAttribute('type', 'number');
    expect(screen.getByLabelText('Издательство')).toBeInTheDocument();
    expect(screen.getByLabelText('Обложка')).toHaveAttribute('type', 'file');
    expect(screen.getByLabelText('Формат')).toHaveValue('epub');
    expect(screen.getByLabelText('Видимость')).toHaveValue('private');
    expect(screen.getByText(
      /Приватная книга будет доступна только вам/,
    )).toBeInTheDocument();
    expect(screen.queryByText('Права на публикацию')).not.toBeInTheDocument();
  });

  it('требует основание и подтверждение для публичной книги', async () => {
    mockKnowledgeApi();
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    await browser.selectOptions(screen.getByLabelText('Видимость'), 'public');

    const submit = screen.getByRole('button', { name: 'Загрузить' });
    expect(screen.getByText('Права на публикацию')).toBeInTheDocument();
    expect(screen.getByRole('radio', { name: /Я автор произведения/ }))
      .not.toBeChecked();
    expect(screen.getByRole('radio', { name: /Я распространяю произведение/ }))
      .not.toBeChecked();
    expect(screen.getByRole('checkbox', { name: /Я подтверждаю достоверность/ }))
      .not.toBeChecked();
    expect(submit).toBeDisabled();

    await browser.click(screen.getByRole('radio', { name: /Я автор произведения/ }));
    expect(submit).toBeDisabled();
    await browser.click(screen.getByRole('checkbox', {
      name: /Я подтверждаю достоверность/,
    }));
    expect(submit).toBeEnabled();
  });

  it.each([
    ['Я автор произведения', 'author'],
    ['Я распространяю произведение', 'authorized_distributor'],
  ])('отправляет выбранное основание «%s»', async (label, basis) => {
    let uploadOptions;
    mockKnowledgeApi({
      '/api/knowledge/books/': (options) => {
        if (options.method === 'POST') {
          uploadOptions = options;
          return Promise.resolve(jsonResponse({ ...publicBook, publication_basis: basis }, 201));
        }
        return Promise.resolve(jsonResponse(page([publicBook])));
      },
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    await fillUploadForm(browser, {
      file: new File(['pdf'], 'book.pdf', { type: 'application/pdf' }),
      format: 'pdf',
      visibility: 'public',
    });
    await browser.click(screen.getByRole('radio', { name: new RegExp(label) }));
    await browser.click(screen.getByRole('checkbox', {
      name: /Я подтверждаю достоверность/,
    }));
    await browser.click(screen.getByRole('button', { name: 'Загрузить' }));

    await waitFor(() => expect(uploadOptions).toBeDefined());
    expect(uploadOptions.body.get('publication_basis')).toBe(basis);
    expect(uploadOptions.body.get('rights_confirmation')).toBe('true');
    expect(uploadOptions.body.get('rights_confirmed_at')).toBeNull();
    expect(uploadOptions.body.get('rights_statement_version')).toBeNull();
  });

  it('не отправляет права для приватной книги', async () => {
    let uploadOptions;
    mockKnowledgeApi({
      '/api/knowledge/books/': (options) => {
        if (options.method === 'POST') {
          uploadOptions = options;
          return Promise.resolve(jsonResponse({ ...libraryBook }, 201));
        }
        return Promise.resolve(jsonResponse(page([publicBook])));
      },
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    await fillUploadForm(browser, {
      file: new File(['pdf'], 'book.pdf', { type: 'application/pdf' }),
      format: 'pdf',
    });
    await browser.click(screen.getByRole('button', { name: 'Загрузить' }));

    await waitFor(() => expect(uploadOptions).toBeDefined());
    expect(uploadOptions.body.get('publication_basis')).toBeNull();
    expect(uploadOptions.body.get('rights_confirmation')).toBeNull();
  });

  it('извлекает EPUB metadata один раз и сохраняет последующий ручной ввод', async () => {
    const previewResponse = deferred();
    let previewOptions;
    mockKnowledgeApi({
      '/api/knowledge/books/preview/': (options) => {
        previewOptions = options;
        return previewResponse.promise;
      },
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    const file = new File(['epub-content'], 'metadata.epub', {
      type: 'application/epub+zip',
    });
    await browser.upload(screen.getByLabelText('Файл'), file);

    expect(screen.getByRole('status')).toHaveTextContent('Извлекаем данные…');
    expect(screen.getByRole('button', { name: 'Загрузить' })).toBeDisabled();
    expect(previewOptions.body).toBeInstanceOf(FormData);
    expect(previewOptions.body.get('file')).toEqual(file);
    expect(previewOptions.headers).not.toHaveProperty('Content-Type');

    previewResponse.resolve(jsonResponse({
      title: 'Название из EPUB',
      author: 'Автор из EPUB',
      language: 'ru',
      publisher: 'EPUB Press',
      year: 2024,
      cover: 'data:image/jpeg;base64,Y292ZXI=',
    }));

    expect(await screen.findByDisplayValue('Название из EPUB')).toBeInTheDocument();
    expect(screen.getByDisplayValue('Автор из EPUB')).toBeInTheDocument();
    expect(screen.getByLabelText('Язык')).toHaveValue('ru');
    expect(screen.getByLabelText('Издательство')).toHaveValue('EPUB Press');
    expect(screen.getByLabelText('Год')).toHaveValue(2024);
    expect(screen.getByRole('img', { name: 'Предпросмотр обложки' })).toHaveAttribute(
      'src',
      'data:image/jpeg;base64,Y292ZXI=',
    );

    await browser.clear(screen.getByLabelText('Название'));
    await browser.type(screen.getByLabelText('Название'), 'Исправленное название');
    await browser.selectOptions(screen.getByLabelText('Видимость'), 'public');
    expect(screen.getByLabelText('Название')).toHaveValue('Исправленное название');
  });

  it('оставляет ручную загрузку доступной после preview error', async () => {
    const uploadedBook = { ...publicBook, title: 'Ручное название', visibility: 'private' };
    mockKnowledgeApi({
      '/api/knowledge/books/preview/': () => Promise.resolve(
        jsonResponse({ file: ['Повреждённый EPUB'] }, 400),
      ),
      '/api/knowledge/books/': (options) => (
        options.method === 'POST'
          ? Promise.resolve(jsonResponse(uploadedBook, 201))
          : Promise.resolve(jsonResponse(page([publicBook])))
      ),
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    await browser.upload(
      screen.getByLabelText('Файл'),
      new File(['broken'], 'broken.epub', { type: 'application/epub+zip' }),
    );
    expect(await screen.findByText(
      'Не удалось извлечь данные автоматически. Заполните поля вручную.',
    )).toBeInTheDocument();

    await browser.type(screen.getByLabelText('Название'), 'Ручное название');
    await browser.type(screen.getByLabelText('Автор'), 'Ручной автор');
    await browser.click(screen.getByRole('button', { name: 'Загрузить' }));
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: 'Загрузить книгу' })).not.toBeInTheDocument();
    });
  });

  it('не вызывает EPUB preview для PDF', async () => {
    const fetchMock = mockKnowledgeApi();
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    await browser.upload(
      screen.getByLabelText('Файл'),
      new File(['pdf'], 'book.pdf', { type: 'application/pdf' }),
    );

    expect(screen.getByLabelText('Формат')).toHaveValue('pdf');
    expect(fetchMock.mock.calls.map(([path]) => path)).not.toContain(
      '/api/knowledge/books/preview/',
    );
  });

  it('показывает manual cover поверх EPUB preview и отправляет его в FormData', async () => {
    let uploadOptions;
    mockKnowledgeApi({
      '/api/knowledge/books/preview/': () => Promise.resolve(jsonResponse({
        title: 'EPUB title',
        author: 'EPUB author',
        language: null,
        publisher: null,
        year: null,
        cover: 'data:image/jpeg;base64,ZXB1Yg==',
      })),
      '/api/knowledge/books/': (options) => {
        if (options.method === 'POST') {
          uploadOptions = options;
          return Promise.resolve(jsonResponse({ ...publicBook, visibility: 'private' }, 201));
        }
        return Promise.resolve(jsonResponse(page([publicBook])));
      },
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    await browser.upload(
      screen.getByLabelText('Файл'),
      new File(['epub'], 'book.epub', { type: 'application/epub+zip' }),
    );
    await screen.findByDisplayValue('EPUB title');
    const cover = new File(['manual-cover'], 'cover.png', { type: 'image/png' });
    await browser.upload(screen.getByLabelText('Обложка'), cover);

    await waitFor(() => {
      expect(screen.getByText('Выбранная обложка')).toBeInTheDocument();
      expect(screen.getByRole('img', { name: 'Предпросмотр обложки' }).src)
        .not.toContain('ZXB1Yg==');
    });
    await browser.click(screen.getByRole('button', { name: 'Загрузить' }));

    await waitFor(() => expect(uploadOptions).toBeDefined());
    expect(uploadOptions.body.get('cover')).toEqual(cover);
    expect(uploadOptions.body.get('language')).toBeNull();
    expect(uploadOptions.body.get('publisher')).toBeNull();
  });

  it('отправляет FormData и после public upload обновляет каталог', async () => {
    const uploadedBook = {
      ...publicBook,
      id: 'eb56e24a-6c4c-4dbf-903c-768df56e1ed4',
      title: 'Загруженная публичная книга',
      author: 'Новый автор',
      description: 'Новое описание',
      format: 'pdf',
      can_edit: true,
    };
    let booksReads = 0;
    let uploadOptions;
    mockKnowledgeApi({
      '/api/knowledge/books/': (options) => {
        if (options.method === 'POST') {
          uploadOptions = options;
          return Promise.resolve(jsonResponse(uploadedBook, 201));
        }
        booksReads += 1;
        const books = booksReads === 1
          ? [publicBook]
          : [uploadedBook, publicBook];
        return Promise.resolve(jsonResponse(page(books)));
      },
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    const values = await fillUploadForm(browser, {
      file: new File(['pdf-content'], 'book.pdf', { type: 'application/pdf' }),
      format: 'pdf',
      visibility: 'public',
    });
    await browser.click(screen.getByRole('radio', { name: /Я автор произведения/ }));
    await browser.click(screen.getByRole('checkbox', {
      name: /Я подтверждаю достоверность/,
    }));
    expect(screen.getByLabelText('Файл').files).toHaveLength(1);
    await browser.click(screen.getByRole('button', { name: 'Загрузить' }));

    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: 'Загрузить книгу' })).not.toBeInTheDocument();
    });
    expect(screen.getByRole('heading', { name: uploadedBook.title })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Редактировать' })).not.toBeInTheDocument();
    expect(uploadOptions.body).toBeInstanceOf(FormData);
    expect(uploadOptions.headers).not.toHaveProperty('Content-Type');
    expect(uploadOptions.body.get('file')).toEqual(values.file);
    expect(uploadOptions.body.get('title')).toBe(values.title);
    expect(uploadOptions.body.get('author')).toBe(values.author);
    expect(uploadOptions.body.get('description')).toBe(values.description);
    expect(uploadOptions.body.get('format')).toBe('pdf');
    expect(uploadOptions.body.get('visibility')).toBe('public');
    expect(uploadOptions.body.get('publication_basis')).toBe('author');
    expect(uploadOptions.body.get('rights_confirmation')).toBe('true');
    expect(uploadOptions.body.get('language')).toBe(values.language);
    expect(uploadOptions.body.get('year')).toBe(values.year);
    expect(uploadOptions.body.get('publisher')).toBe(values.publisher);

    await browser.click(screen.getByRole('button', { name: 'Загрузить книгу' }));
    expect(screen.getByLabelText('Название')).toHaveValue('');
    expect(screen.getByLabelText('Автор')).toHaveValue('');
    expect(screen.getByLabelText('Описание')).toHaveValue('');
    expect(screen.getByLabelText('Язык')).toHaveValue('');
    expect(screen.getByLabelText('Год')).toHaveValue(null);
    expect(screen.getByLabelText('Издательство')).toHaveValue('');
    expect(screen.getByLabelText('Формат')).toHaveValue('epub');
    expect(screen.getByLabelText('Видимость')).toHaveValue('private');
    expect(screen.queryByText('Права на публикацию')).not.toBeInTheDocument();
    expect(screen.getByLabelText('Файл').files).toHaveLength(0);
  });

  it('показывает publication badge только для подтверждённых оснований', async () => {
    const authorBook = {
      ...publicBook,
      id: '102de39a-2e75-4c91-991e-3ba77ad81527',
      title: 'Книга автора',
      publication_basis: 'author',
    };
    const distributorBook = {
      ...publicBook,
      id: '168cfaaf-adc4-4893-92d1-d5eb97dfc424',
      title: 'Книга распространителя',
      publication_basis: 'authorized_distributor',
    };
    mockKnowledgeApi({
      '/api/knowledge/books/': () => Promise.resolve(
        jsonResponse(page([authorBook, distributorBook, publicBook])),
      ),
    });
    renderPage();

    expect(await screen.findByText('От автора')).toBeInTheDocument();
    expect(screen.getByText('Опубликовано пользователем')).toBeInTheDocument();
    const legacyCard = screen.getByRole('heading', { name: publicBook.title })
      .closest('article');
    expect(within(legacyCard).queryByText('От автора')).not.toBeInTheDocument();
    expect(within(legacyCard).queryByText('Опубликовано пользователем'))
      .not.toBeInTheDocument();
  });

  it.each([
    [400, { title: ['Название обязательно.'] }, 'Название обязательно.'],
    [403, { detail: 'Профиль автора не найден.' }, 'Загрузка доступна только пользователям с профилем автора.'],
    [500, { detail: 'Ошибка сервера.' }, 'Не удалось загрузить книгу. Проверьте соединение и попробуйте ещё раз.'],
  ])('оставляет форму заполненной и показывает безопасную ошибку при %s', async (
    responseStatus,
    responseBody,
    expectedError,
  ) => {
    mockKnowledgeApi({
      '/api/knowledge/books/': (options) => {
        if (options.method === 'POST') {
          return Promise.resolve(jsonResponse(responseBody, responseStatus));
        }
        return Promise.resolve(jsonResponse(page([publicBook])));
      },
    });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    const values = await fillUploadForm(browser);
    await browser.click(screen.getByRole('button', { name: 'Загрузить' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(expectedError);
    expect(screen.getByRole('dialog', { name: 'Загрузить книгу' })).toBeInTheDocument();
    expect(screen.getByLabelText('Название')).toHaveValue(values.title);
    expect(screen.getByLabelText('Автор')).toHaveValue(values.author);
    expect(screen.getByLabelText('Описание')).toHaveValue(values.description);
  });

  it('блокирует повторный submit, пока upload не завершён', async () => {
    const uploadResponse = deferred();
    const uploadHandler = vi.fn((options) => {
      if (options.method === 'POST') return uploadResponse.promise;
      return Promise.resolve(jsonResponse(page([publicBook])));
    });
    mockKnowledgeApi({ '/api/knowledge/books/': uploadHandler });
    const browser = userEvent.setup();
    renderPage();

    await browser.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
    await fillUploadForm(browser);
    await browser.click(screen.getByRole('button', { name: 'Загрузить' }));

    const pendingButton = screen.getByRole('button', { name: 'Загружаем…' });
    expect(pendingButton).toBeDisabled();
    await browser.keyboard('{Escape}{Tab}');
    expect(screen.getByRole('dialog')).toHaveFocus();
    await browser.click(pendingButton);
    expect(uploadHandler.mock.calls.filter(([options]) => options?.method === 'POST')).toHaveLength(1);

    uploadResponse.resolve(jsonResponse({ ...publicBook, visibility: 'private' }, 201));
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: 'Загрузить книгу' })).not.toBeInTheDocument();
    });
  });
});
