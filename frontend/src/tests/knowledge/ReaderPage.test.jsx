import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { clearSession, saveSession } from '../../api/client.js';
import { AuthContext } from '../../auth/useAuth.js';
import { jsonResponse, mockUser } from '../testData.js';
import ReaderPage from '../../pages/knowledge/reader/ReaderPage.jsx';

const rendererMocks = vi.hoisted(() => ({
  pdf: vi.fn(),
  epub: vi.fn(),
}));

vi.mock('../../pages/knowledge/reader/PdfReader.jsx', () => ({
  default: (props) => {
    rendererMocks.pdf(props);
    return (
      <div data-testid="pdf-renderer">
        <span>PDF URL: {props.contentUrl}</span>
        <span>PDF page: {props.initialLocation?.page || 1}</span>
        <span>PDF scale: {props.scale}</span>
        <button
          type="button"
          onClick={() => props.onPositionChange({
            reading_location: { type: 'pdf', page: 4 },
            reading_percentage: 42.15,
          })}
        >
          Передвинуть PDF
        </button>
        <button type="button" onClick={() => props.onContentError(new Error('expired'))}>
          Ошибка PDF
        </button>
      </div>
    );
  },
}));

vi.mock('../../pages/knowledge/reader/EpubReader.jsx', () => ({
  default: (props) => {
    rendererMocks.epub(props);
    return (
      <div data-testid="epub-renderer">
        <span>EPUB URL: {props.contentUrl}</span>
        <span>EPUB location: {props.initialLocation?.location || 'start'}</span>
        <span>EPUB font: {props.fontSize}</span>
        <button
          type="button"
          onClick={() => props.onPositionChange({
            reading_location: { type: 'epub', location: 'epubcfi(/6/8!/4/2)' },
            reading_percentage: 63.25,
          })}
        >
          Передвинуть EPUB
        </button>
      </div>
    );
  },
}));

const bookId = '7da55fa2-b522-4c4c-95fe-18d1c8111480';
const bookPath = `/api/knowledge/books/${bookId}/`;
const contentPath = `/api/knowledge/books/${bookId}/content/`;
const progressReadPath = `/api/knowledge/books/${bookId}/progress/`;
const progressWritePath = `/api/knowledge/library/${bookId}/progress/`;

function book(format = 'pdf', changes = {}) {
  return {
    id: bookId,
    title: format === 'pdf' ? 'Книга в PDF' : 'Книга в EPUB',
    author: 'Автор книги',
    description: '',
    format,
    visibility: 'public',
    status: 'ready',
    publication_basis: null,
    rights_confirmed_at: null,
    rights_statement_version: null,
    ...changes,
  };
}

function mockReaderApi({
  format = 'pdf',
  bookHandler,
  bookData,
  contentHandler,
  savedProgress = {
    reading_location: null,
    reading_percentage: null,
    updated_at: null,
  },
  progressReadHandler,
  progressHandler,
} = {}) {
  const handlers = {
    [bookPath]: bookHandler || (() => Promise.resolve(
      jsonResponse(bookData || book(format)),
    )),
    [contentPath]: contentHandler || (() => Promise.resolve(jsonResponse({
      url: `https://s3.example.test/${format}-book`,
      expires_in: 300,
    }))),
    [progressReadPath]: progressReadHandler || (() => Promise.resolve(
      jsonResponse(savedProgress),
    )),
    [progressWritePath]: progressHandler || (() => Promise.resolve(jsonResponse({ ok: true }))),
  };
  const fetchMock = vi.fn((url, options) => {
    const handler = handlers[url];
    if (!handler) throw new Error(`Неожиданный запрос: ${url}`);
    return handler(options);
  });
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

function renderReader(authStatus = 'anonymous') {
  if (authStatus === 'authenticated') {
    saveSession({ access: 'reader-token', user: mockUser });
  }

  return render(
    <MemoryRouter initialEntries={[`/knowledge/books/${bookId}/read`]}>
      <AuthContext.Provider value={{
        status: authStatus,
        user: authStatus === 'authenticated' ? mockUser : null,
      }}>
        <Routes>
          <Route path="/knowledge/books/:id/read" element={<ReaderPage />} />
        </Routes>
      </AuthContext.Provider>
    </MemoryRouter>,
  );
}

afterEach(() => {
  cleanup();
  clearSession();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  rendererMocks.pdf.mockClear();
  rendererMocks.epub.mockClear();
  delete HTMLElement.prototype.requestFullscreen;
  delete document.exitFullscreen;
  delete document.fullscreenElement;
});

describe('ReaderPage', () => {
  it('открывает public PDF анонимно без library и progress запросов', async () => {
    const fetchMock = mockReaderApi();

    renderReader();

    expect(await screen.findByTestId('pdf-renderer')).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Книга в PDF' })).toBeInTheDocument();
    expect(screen.getByText('PDF URL: https://s3.example.test/pdf-book')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Во весь экран' })).toBeInTheDocument();
    expect(screen.queryByText('О публикации')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Передвинуть PDF' }));
    expect(screen.getByLabelText('Прогресс чтения')).toHaveTextContent('42%');

    const requestedPaths = fetchMock.mock.calls.map(([path]) => path);
    expect(requestedPaths).toEqual(expect.arrayContaining([bookPath, contentPath]));
    expect(requestedPaths).not.toContain(progressReadPath);
    expect(requestedPaths).not.toContain(progressWritePath);
    for (const [path, options] of fetchMock.mock.calls) {
      if ([bookPath, contentPath].includes(path)) {
        expect(options.headers).toBeUndefined();
      }
    }
  });

  it.each([
    [
      'author',
      'Опубликовано автором.',
      'Автор подтвердил право разместить произведение на платформе Опенпейч.',
    ],
    [
      'authorized_distributor',
      'Размещено пользователем Опенпейч.',
      /Пользователь подтвердил наличие необходимых прав/,
    ],
  ])('показывает сведения о публичной публикации для %s', async (
    publicationBasis,
    heading,
    description,
  ) => {
    mockReaderApi({
      bookData: book('pdf', { publication_basis: publicationBasis }),
    });
    const browser = userEvent.setup();
    renderReader();

    await screen.findByTestId('pdf-renderer');
    await browser.click(screen.getByText('О публикации'));
    expect(screen.getByText(heading)).toBeInTheDocument();
    expect(screen.getByText(description)).toBeInTheDocument();
    expect(screen.getByText(
      'Опенпейч не подтверждает авторство или наличие прав самостоятельно.',
    )).toBeInTheDocument();
  });

  it('выбирает EPUB renderer по metadata книги', async () => {
    mockReaderApi({ format: 'epub' });

    renderReader();

    expect(await screen.findByTestId('epub-renderer')).toBeInTheDocument();
    expect(screen.queryByTestId('pdf-renderer')).not.toBeInTheDocument();
  });

  it('показывает error state и повторяет content request', async () => {
    let contentRequests = 0;
    mockReaderApi({
      contentHandler: () => {
        contentRequests += 1;
        return Promise.resolve(contentRequests === 1
          ? jsonResponse({ detail: 'Временная ошибка' }, 500)
          : jsonResponse({ url: 'https://s3.example.test/retry', expires_in: 300 }));
      },
    });
    const browser = userEvent.setup();

    renderReader();

    expect(await screen.findByRole('heading', { name: 'Не удалось открыть книгу.' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Назад' })).toHaveAttribute('href', '/knowledge');
    await browser.click(screen.getByRole('button', { name: 'Повторить' }));

    expect(await screen.findByText('PDF URL: https://s3.example.test/retry')).toBeInTheDocument();
    expect(contentRequests).toBe(2);
  });

  it('показывает отказ backend как нормальную ошибку доступа', async () => {
    mockReaderApi({
      bookHandler: () => Promise.resolve(jsonResponse({ detail: 'Нет доступа' }, 403)),
    });

    renderReader('authenticated');

    expect(await screen.findByRole('heading', {
      name: 'У вас нет доступа к этой книге.',
    })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Повторить' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Назад' })).toBeInTheDocument();
  });

  it('начинает с первой страницы, когда сохранённого прогресса нет', async () => {
    const fetchMock = mockReaderApi();

    renderReader('authenticated');

    expect(await screen.findByText('PDF page: 1')).toBeInTheDocument();
    expect(screen.getByLabelText('Прогресс чтения')).toHaveTextContent('0%');
    expect(fetchMock).toHaveBeenCalledWith(progressReadPath, expect.objectContaining({
      headers: expect.objectContaining({ Authorization: 'Bearer reader-token' }),
    }));
  });

  it('восстанавливает прогресс 21-й книги без запроса списка библиотеки', async () => {
    const progressHandler = vi.fn(() => Promise.resolve(jsonResponse({ ok: true })));
    const fetchMock = mockReaderApi({
      savedProgress: {
        reading_location: { type: 'pdf', page: 7 },
        reading_percentage: '36.40',
        updated_at: '2026-09-10T10:00:00Z',
      },
      progressHandler,
    });

    renderReader('authenticated');

    expect(await screen.findByText('PDF page: 7')).toBeInTheDocument();
    expect(screen.getByLabelText('Прогресс чтения')).toHaveTextContent('36%');
    for (const path of [bookPath, contentPath]) {
      expect(fetchMock).toHaveBeenCalledWith(path, expect.objectContaining({
        headers: expect.objectContaining({ Authorization: 'Bearer reader-token' }),
      }));
    }
    expect(fetchMock).toHaveBeenCalledWith(progressReadPath, expect.objectContaining({
      headers: expect.objectContaining({ Authorization: 'Bearer reader-token' }),
    }));
    expect(fetchMock.mock.calls.map(([path]) => path)).not.toContain(
      '/api/knowledge/library/',
    );

    vi.useFakeTimers();
    fireEvent.click(screen.getByRole('button', { name: 'Передвинуть PDF' }));
    expect(screen.getByLabelText('Прогресс чтения')).toHaveTextContent('42%');
    expect(progressHandler).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });

    expect(progressHandler).toHaveBeenCalledWith(expect.objectContaining({
      method: 'PATCH',
      body: JSON.stringify({
        reading_location: { type: 'pdf', page: 4 },
        reading_percentage: 42.15,
      }),
      headers: expect.objectContaining({
        Authorization: 'Bearer reader-token',
        'Content-Type': 'application/json',
      }),
    }));
  });

  it('не затирает некорректную закладку первой страницей', async () => {
    const progressHandler = vi.fn();
    mockReaderApi({
      savedProgress: { reading_location: { type: 'pdf', page: 'ошибка' } },
      progressHandler,
    });
    const view = renderReader('authenticated');
    expect(await screen.findByText('Не удалось загрузить закладку.')).toBeInTheDocument();
    view.unmount();
    expect(progressHandler).not.toHaveBeenCalled();
  });

  it.each(['pdf', 'epub'])('при скрытии страницы отправляет одну авторизованную закладку %s', async format => {
    const progressHandler = vi.fn().mockResolvedValue(jsonResponse({ ok: true }));
    mockReaderApi({ format, progressHandler });
    const view = renderReader('authenticated');
    fireEvent.click(await screen.findByRole('button', { name: /Передвинуть/ }));
    fireEvent(document, new Event('visibilitychange'));
    expect(progressHandler).not.toHaveBeenCalled();
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
    await act(async () => {
      fireEvent(document, new Event('visibilitychange'));
      expect(progressHandler).toHaveBeenCalledTimes(1);
      fireEvent(window, new Event('pagehide'));
    });
    view.unmount();
    fireEvent(window, new Event('pagehide'));
    expect(progressHandler).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({
      method: 'PATCH',
      keepalive: true,
      headers: expect.objectContaining({ Authorization: 'Bearer reader-token' }),
    }));
    expect(JSON.parse(progressHandler.mock.calls[0][0].body).reading_location.type).toBe(format);
  });

  it('не отправляет отложенную закладку от имени другого пользователя', async () => {
    const progressHandler = vi.fn();
    mockReaderApi({ progressHandler });
    const view = renderReader('authenticated');
    fireEvent.click(await screen.findByRole('button', { name: 'Передвинуть PDF' }));
    clearSession();
    saveSession({ access: 'another-token', user: { name: 'Елена', email: 'elena@example.test' } });
    fireEvent(window, new Event('pagehide'));
    view.unmount();
    expect(progressHandler).not.toHaveBeenCalled();
  });

  it('при pagehide не пишет закладку анонимного читателя', async () => {
    const progressHandler = vi.fn();
    mockReaderApi({ progressHandler });
    renderReader();
    fireEvent.click(await screen.findByRole('button', { name: 'Передвинуть PDF' }));
    fireEvent(window, new Event('pagehide'));
    expect(progressHandler).not.toHaveBeenCalled();
  });

  it('не заменяет закладку первой страницей при ошибке чтения, предлагает повторить', async () => {
    const progressReadHandler = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ detail: 'Временная ошибка' }, 503))
      .mockResolvedValueOnce(jsonResponse({
        reading_location: { type: 'pdf', page: 10 },
        reading_percentage: '50.00',
      }));
    const progressHandler = vi.fn();
    mockReaderApi({ progressReadHandler, progressHandler });
    const view = renderReader('authenticated');

    expect(await screen.findByRole('heading', { name: 'Не удалось загрузить закладку.' }))
      .toBeInTheDocument();
    expect(rendererMocks.pdf).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Повторить' }));
    expect(await screen.findByText('PDF page: 10')).toBeInTheDocument();
    view.unmount();
    expect(progressHandler).not.toHaveBeenCalled();
  });

  it('отменяет отложенную запись при быстром возврате на сохранённую страницу', async () => {
    const progressHandler = vi.fn();
    mockReaderApi({
      savedProgress: { reading_location: { page: 10, type: 'pdf' }, reading_percentage: '50.00' },
      progressHandler,
    });
    const view = renderReader('authenticated');
    await screen.findByText('PDF page: 10');
    const { onPositionChange } = rendererMocks.pdf.mock.calls.at(-1)[0];
    vi.useFakeTimers();
    await act(async () => {
      onPositionChange({ reading_location: { type: 'pdf', page: 11 }, reading_percentage: 55 });
      await vi.advanceTimersByTimeAsync(4500);
      onPositionChange({ reading_location: { type: 'pdf', page: 10 }, reading_percentage: 50 });
      await vi.advanceTimersByTimeAsync(5000);
    });
    view.unmount();
    expect(progressHandler).not.toHaveBeenCalled();
  });

  it('дожидается начатой записи перед сохранением последней позиции при уходе', async () => {
    let finish;
    const progressHandler = vi.fn()
      .mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }))
      .mockResolvedValueOnce(jsonResponse({ ok: true }));
    mockReaderApi({
      savedProgress: { reading_location: { type: 'pdf', page: 10 }, reading_percentage: 50 },
      progressHandler,
    });
    const view = renderReader('authenticated');
    await screen.findByText('PDF page: 10');
    const { onPositionChange } = rendererMocks.pdf.mock.calls.at(-1)[0];
    vi.useFakeTimers();
    await act(async () => {
      onPositionChange({ reading_location: { type: 'pdf', page: 11 }, reading_percentage: 55 });
      await vi.advanceTimersByTimeAsync(5000);
      onPositionChange({ reading_location: { type: 'pdf', page: 10 }, reading_percentage: 50 });
    });
    fireEvent(window, new Event('pagehide'));
    view.unmount();
    expect(progressHandler).toHaveBeenCalledTimes(1);
    await act(async () => {
      finish(jsonResponse({ ok: true }));
      await vi.advanceTimersByTimeAsync(5000);
    });
    expect(progressHandler.mock.calls.map(([options]) => JSON.parse(options.body).reading_location.page))
      .toEqual([11, 10]);
    expect(progressHandler.mock.calls.every(([options]) => options.keepalive)).toBe(true);
  });

  it('при сбое модуля читалки предлагает перезагрузить страницу', async () => {
    mockReaderApi();
    const log = vi.spyOn(console, 'error').mockImplementation(() => {});
    rendererMocks.pdf.mockImplementation(() => { throw new Error('Failed to fetch module'); });
    try {
      renderReader();
      expect(await screen.findByRole('button', { name: 'Перезагрузить' })).toBeInTheDocument();
      expect(screen.getByRole('link', { name: 'Назад' })).toHaveAttribute('href', '/knowledge');
      expect(log).toHaveBeenCalledWith(expect.objectContaining({ event: 'reader_error' }));
    } finally {
      rendererMocks.pdf.mockReset();
    }
  });

  it('меняет PDF scale кнопками без пересоздания документа', async () => {
    mockReaderApi();
    const browser = userEvent.setup();
    renderReader();

    expect(await screen.findByText('PDF scale: 1')).toBeInTheDocument();
    await browser.click(screen.getByRole('button', { name: 'Увеличить масштаб' }));

    expect(screen.getByText('PDF scale: 1.15')).toBeInTheDocument();
    expect(rendererMocks.pdf.mock.calls.at(-1)[0].contentUrl).toBe(
      'https://s3.example.test/pdf-book',
    );
  });

  it('уменьшает PDF scale до 35%', async () => {
    mockReaderApi();
    const browser = userEvent.setup();
    renderReader();
    await screen.findByText('PDF scale: 1');
    const decreaseZoom = screen.getByRole('button', { name: 'Уменьшить масштаб' });

    for (let step = 0; step < 5; step += 1) {
      await browser.click(decreaseZoom);
    }

    expect(screen.getByText('PDF scale: 0.35')).toBeInTheDocument();
    expect(screen.getByText('35%')).toBeInTheDocument();
    expect(decreaseZoom).toBeDisabled();
  });

  it('восстанавливает EPUB location, меняет font size и сохраняет CFI', async () => {
    const savedCfi = 'epubcfi(/6/4!/4/2)';
    const progressHandler = vi.fn(() => Promise.resolve(jsonResponse({ ok: true })));
    mockReaderApi({
      format: 'epub',
      savedProgress: {
        reading_location: { type: 'epub', location: savedCfi },
        reading_percentage: '22.80',
        updated_at: '2026-09-10T10:00:00Z',
      },
      progressHandler,
    });
    const browser = userEvent.setup();

    renderReader('authenticated');

    expect(await screen.findByText(`EPUB location: ${savedCfi}`)).toBeInTheDocument();
    await browser.click(screen.getByRole('button', { name: 'Увеличить размер текста' }));
    expect(screen.getByText('EPUB font: 110')).toBeInTheDocument();

    vi.useFakeTimers();
    fireEvent.click(screen.getByRole('button', { name: 'Передвинуть EPUB' }));
    expect(screen.getByLabelText('Прогресс чтения')).toHaveTextContent('63%');
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });

    expect(progressHandler.mock.calls[0][0].body).toBe(JSON.stringify({
      reading_location: { type: 'epub', location: 'epubcfi(/6/8!/4/2)' },
      reading_percentage: 63.25,
    }));
  });

  it('оставляет reader рабочим при ошибке сохранения и пробует снова', async () => {
    let saveAttempts = 0;
    const progressHandler = vi.fn(() => {
      saveAttempts += 1;
      return Promise.resolve(saveAttempts === 1
        ? jsonResponse({ detail: 'Ошибка сохранения' }, 500)
        : jsonResponse({ ok: true }));
    });
    mockReaderApi({ progressHandler });
    renderReader('authenticated');
    await screen.findByTestId('pdf-renderer');

    vi.useFakeTimers();
    fireEvent.click(screen.getByRole('button', { name: 'Передвинуть PDF' }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });

    expect(screen.getByText('Не удалось сохранить прогресс')).toBeInTheDocument();
    expect(screen.getByTestId('pdf-renderer')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Передвинуть PDF' }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });
    expect(progressHandler).toHaveBeenCalledTimes(2);
  });

  it('обновляет истёкший content URL один раз и сохраняет текущую позицию', async () => {
    let contentRequests = 0;
    mockReaderApi({
      contentHandler: () => {
        contentRequests += 1;
        return Promise.resolve(jsonResponse({
          url: `https://s3.example.test/url-${contentRequests}`,
          expires_in: 300,
        }));
      },
    });
    const browser = userEvent.setup();
    renderReader();

    expect(await screen.findByText('PDF URL: https://s3.example.test/url-1')).toBeInTheDocument();
    await browser.click(screen.getByRole('button', { name: 'Передвинуть PDF' }));
    await browser.click(screen.getByRole('button', { name: 'Ошибка PDF' }));

    expect(await screen.findByText('PDF URL: https://s3.example.test/url-2')).toBeInTheDocument();
    expect(screen.getByText('PDF page: 4')).toBeInTheDocument();

    await browser.click(screen.getByRole('button', { name: 'Ошибка PDF' }));
    expect(await screen.findByRole('heading', {
      name: 'Не удалось загрузить содержимое книги.',
    })).toBeInTheDocument();
    expect(contentRequests).toBe(2);
  });

  it('пытается сохранить последнюю позицию при уходе со страницы', async () => {
    const progressHandler = vi.fn(() => Promise.resolve(jsonResponse({ ok: true })));
    mockReaderApi({ progressHandler });
    const view = renderReader('authenticated');
    await screen.findByTestId('pdf-renderer');

    fireEvent.click(screen.getByRole('button', { name: 'Передвинуть PDF' }));
    view.unmount();

    expect(progressHandler).toHaveBeenCalledTimes(1);
  });

  it('следит за нативным fullscreen состоянием, включая выход по Esc', async () => {
    mockReaderApi();
    let fullscreenElement = null;
    Object.defineProperty(document, 'fullscreenElement', {
      configurable: true,
      get: () => fullscreenElement,
    });
    document.exitFullscreen = vi.fn(async () => {
      fullscreenElement = null;
      document.dispatchEvent(new Event('fullscreenchange'));
    });
    HTMLElement.prototype.requestFullscreen = vi.fn(async function requestFullscreen() {
      fullscreenElement = this;
      document.dispatchEvent(new Event('fullscreenchange'));
    });
    const browser = userEvent.setup();
    renderReader();
    await screen.findByTestId('pdf-renderer');

    await browser.click(screen.getByRole('button', { name: 'Во весь экран' }));
    expect(screen.getByRole('button', { name: 'Выйти из полного экрана' })).toBeInTheDocument();

    fullscreenElement = null;
    await act(async () => {
      document.dispatchEvent(new Event('fullscreenchange'));
    });
    expect(await screen.findByRole('button', { name: 'Во весь экран' })).toBeInTheDocument();
  });
});
