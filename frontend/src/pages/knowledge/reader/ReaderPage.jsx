import {
  lazy,
  Suspense,
  useCallback,
  useEffect,
  useRef,
  useState,
} from 'react';
import { Link, useParams } from 'react-router-dom';

import {
  getKnowledgeBook,
  getKnowledgeBookContent,
  getKnowledgeBookProgress,
} from '../../../api/knowledge.js';
import useAuth from '../../../auth/useAuth.js';
import ReaderToolbar from './ReaderToolbar.jsx';
import createProgressSaver from './progressSaver.js';
import ReaderBoundary from './ReaderBoundary.jsx';

const MAX_CONTENT_REFRESHES = 1;
const PdfReader = lazy(() => import('./PdfReader.jsx'));
const EpubReader = lazy(() => import('./EpubReader.jsx'));

function clamp(value, minimum, maximum) {
  return Math.min(maximum, Math.max(minimum, value));
}

function readerErrorMessage(error) {
  if (error?.status === 403) return 'У вас нет доступа к этой книге.';
  if (error?.status === 404) return 'Книга не найдена.';
  return 'Не удалось открыть книгу.';
}

function savedPosition(book, savedProgress) {
  const location = savedProgress?.reading_location;
  const percentage = Number(savedProgress?.reading_percentage);

  if (!location || location.type !== book.format) return null;
  if (book.format === 'pdf' && (!Number.isInteger(location.page) || location.page < 1)) {
    return null;
  }
  if (book.format === 'epub' && (typeof location.location !== 'string' || !location.location)) return null;

  return {
    reading_location: location,
    reading_percentage: clamp(Number.isFinite(percentage) ? percentage : 0, 0, 100),
  };
}

export default function ReaderPage() {
  const { id: bookId } = useParams();
  const { status: authStatus } = useAuth();
  return (
    <ReaderBoundary key={bookId}>
      <BookReader bookId={bookId} authStatus={authStatus} />
    </ReaderBoundary>
  );
}

function BookReader({ bookId, authStatus }) {
  const authenticated = authStatus === 'authenticated';
  const readerRef = useRef(null);
  const loadIdRef = useRef(0);
  const progressSaverRef = useRef(null);
  const positionRef = useRef(null);
  const refreshAttemptsRef = useRef(0);
  const refreshingRef = useRef(false);
  const [reader, setReader] = useState({
    status: 'loading',
    book: null,
    contentUrl: '',
    initialLocation: null,
    error: '',
  });
  const [contentVersion, setContentVersion] = useState(0);
  const [progress, setProgress] = useState(0);
  const [saveStatus, setSaveStatus] = useState('idle');
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [isFullscreen, setIsFullscreen] = useState(false);
  const [zoom, setZoom] = useState(1);
  const [fontSize, setFontSize] = useState(100);

  const loadReader = useCallback(async () => {
    const loadId = loadIdRef.current + 1;
    loadIdRef.current = loadId;
    refreshAttemptsRef.current = 0;
    refreshingRef.current = false;
    progressSaverRef.current?.flush();
    progressSaverRef.current = null;
    positionRef.current = null;
    setReader((current) => ({ ...current, status: 'loading', error: '' }));
    setProgress(0);
    setSaveStatus('idle');
    setIsRefreshing(false);

    try {
      const [book, content, savedProgress] = await Promise.all([
        getKnowledgeBook(bookId, authenticated),
        getKnowledgeBookContent(bookId, authenticated),
        authenticated ? getKnowledgeBookProgress(bookId).catch(() => null) : null,
      ]);

      if (loadIdRef.current !== loadId) return;
      if (!['pdf', 'epub'].includes(book.format)) {
        throw new Error('Unsupported book format.');
      }

      // Только явный пустой ответ API означает, что у читателя пока нет закладки.
      const position = savedPosition(book, savedProgress);
      if (authenticated && savedProgress?.reading_location !== null && !position) {
        setReader((current) => ({ ...current, status: 'bookmark-error' }));
        return;
      }

      positionRef.current = position;
      if (authenticated) {
        progressSaverRef.current = createProgressSaver(bookId, position, (status) => {
          if (loadIdRef.current === loadId) setSaveStatus(status);
        });
      }
      setProgress(position?.reading_percentage || 0);
      setReader({
        status: 'ready',
        book,
        contentUrl: content.url,
        initialLocation: position?.reading_location || null,
        error: '',
      });
      setContentVersion((version) => version + 1);
    } catch (error) {
      if (loadIdRef.current !== loadId) return;
      setReader((current) => ({
        ...current,
        status: 'error',
        error: readerErrorMessage(error),
      }));
    }
  }, [authenticated, bookId]);

  useEffect(() => {
    if (authStatus !== 'loading') loadReader();

    function flush() {
      progressSaverRef.current?.flush();
    }

    function onVisibilityChange() {
      if (document.visibilityState === 'hidden') flush();
    }

    document.addEventListener('visibilitychange', onVisibilityChange);
    window.addEventListener('pagehide', flush);
    return () => {
      document.removeEventListener('visibilitychange', onVisibilityChange);
      window.removeEventListener('pagehide', flush);
      loadIdRef.current += 1;
      flush();
      progressSaverRef.current = null;
    };
  }, [authStatus, loadReader]);

  const handlePositionChange = useCallback((nextPosition) => {
    const percentage = clamp(Number(nextPosition.reading_percentage) || 0, 0, 100);
    const position = {
      reading_location: nextPosition.reading_location,
      reading_percentage: Number(percentage.toFixed(2)),
    };
    positionRef.current = position;
    setProgress(position.reading_percentage);
    progressSaverRef.current?.schedule(position);
    if (document.visibilityState === 'hidden') progressSaverRef.current?.flush();
  }, []);

  const handleContentError = useCallback(async () => {
    if (refreshingRef.current) return;
    // Один повтор обновляет истёкший URL и не зацикливается на повреждённом файле.
    if (refreshAttemptsRef.current >= MAX_CONTENT_REFRESHES) {
      setReader((current) => ({
        ...current,
        status: 'error',
        error: 'Не удалось загрузить содержимое книги.',
      }));
      return;
    }

    const loadId = loadIdRef.current;
    refreshAttemptsRef.current += 1;
    refreshingRef.current = true;
    setIsRefreshing(true);

    try {
      const content = await getKnowledgeBookContent(bookId, authenticated);
      if (loadIdRef.current !== loadId) return;
      setReader((current) => ({
        ...current,
        contentUrl: content.url,
        initialLocation: positionRef.current?.reading_location || current.initialLocation,
      }));
      setContentVersion((version) => version + 1);
    } catch {
      if (loadIdRef.current === loadId) {
        setReader((current) => ({
          ...current,
          status: 'error',
          error: 'Не удалось обновить доступ к книге.',
        }));
      }
    } finally {
      if (loadIdRef.current === loadId) {
        refreshingRef.current = false;
        setIsRefreshing(false);
      }
    }
  }, [authenticated, bookId]);

  useEffect(() => {
    function handleFullscreenChange() {
      setIsFullscreen(document.fullscreenElement === readerRef.current);
    }

    document.addEventListener('fullscreenchange', handleFullscreenChange);
    return () => document.removeEventListener('fullscreenchange', handleFullscreenChange);
  }, []);

  async function toggleFullscreen() {
    try {
      if (document.fullscreenElement) {
        await document.exitFullscreen();
      } else {
        await readerRef.current?.requestFullscreen();
      }
    } catch {
      // Если браузер запретил полноэкранный режим, продолжаем чтение в окне.
    }
  }

  if (authStatus === 'loading' || reader.status === 'loading') {
    return (
      <main className="reader-state" aria-busy="true">
        <p>Открываем книгу…</p>
      </main>
    );
  }

  const bookmarkError = reader.status === 'bookmark-error';
  if (bookmarkError || reader.status === 'error') {
    return (
      <main className="reader-state reader-error-state">
        <p className="section-kicker">База знаний</p>
        <h1>{bookmarkError ? 'Не удалось загрузить закладку.' : reader.error}</h1>
        <p>{bookmarkError
          ? 'Позиция чтения не изменена. Повторите загрузку, чтобы продолжить с сохранённого места.'
          : 'Проверьте доступ к книге или попробуйте получить файл ещё раз.'}</p>
        <div>
          <button type="button" onClick={loadReader}>Повторить</button>
          <Link to="/knowledge">Назад</Link>
        </div>
      </main>
    );
  }

  const rendererProps = {
    contentUrl: reader.contentUrl,
    initialLocation: reader.initialLocation,
    onPositionChange: handlePositionChange,
    onContentError: handleContentError,
  };

  return (
    <main className="reader-page" ref={readerRef}>
      <ReaderToolbar
        book={reader.book}
        progress={progress}
        zoom={zoom}
        fontSize={fontSize}
        isFullscreen={isFullscreen}
        saveStatus={saveStatus}
        onZoomChange={(change) => setZoom((value) => (
          Number(clamp(value + change, 0.35, 1.8).toFixed(2))
        ))}
        onFontSizeChange={(change) => setFontSize((value) => (
          clamp(value + change, 80, 140)
        ))}
        onFullscreen={toggleFullscreen}
      />

      <div className="reader-stage">
        {isRefreshing && (
          <p className="reader-refreshing" role="status">Обновляем доступ к книге…</p>
        )}
        {!isRefreshing && (
          <Suspense fallback={<p className="reader-refreshing">Подготавливаем читалку…</p>}>
            {reader.book.format === 'pdf' && (
              <PdfReader key={contentVersion} {...rendererProps} scale={zoom} />
            )}
            {reader.book.format === 'epub' && (
              <EpubReader key={contentVersion} {...rendererProps} fontSize={fontSize} />
            )}
          </Suspense>
        )}
      </div>
    </main>
  );
}
