import { useCallback, useEffect, useRef, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';

import {
  addBookToLibrary,
  getKnowledgeBooks,
  getKnowledgeProfile,
} from '../../api/knowledge.js';
import useAuth from '../../auth/useAuth.js';
import SiteLayout from '../../components/SiteLayout.jsx';
import ArticlesView from './articles/ArticlesView.jsx';
import BookCollection from './books/BookCollection.jsx';
import BookLibraryAction from './books/BookLibraryAction.jsx';
import BookUploadDialog from './books/dialogs/BookUploadDialog.jsx';
import useCollection from './shared/useCollection.js';

function BooksView({
  authStatus,
  booksState,
  booksPage,
  uploadAction,
  addingBookId,
  addError,
  onAddBook,
  onBooksPageChange,
}) {
  const saved = booksState.items.filter(book => book.is_in_library);
  return (
    <div className="knowledge-library-layout">
      <BookCollection
        action={uploadAction}
        id="catalog-title"
        title="Публичные книги"
        state={booksState}
        page={booksPage}
        emptyTitle="Публичных книг пока нет."
        emptyDescription="Каталог наполнится, когда появятся общедоступные книги."
        errorTitle="Не удалось загрузить каталог."
        loadingLabel="Загружаем публичные книги…"
        onPageChange={onBooksPageChange}
        renderBookAction={(book) => (
          <BookLibraryAction
            book={book}
            authStatus={authStatus}
            isAdding={addingBookId === book.id}
            disabled={Boolean(addingBookId)}
            error={addError?.bookId === book.id ? addError.message : ''}
            loginFrom="/knowledge"
            onAdd={() => onAddBook(book.id)}
          />
        )}
      />
      {authStatus === 'authenticated' && (
        <section className="saved-shelf" aria-labelledby="saved-title">
          <h2 id="saved-title"><Link to="/knowledge/library">Моя библиотека</Link></h2>
          {saved.length > 0 && (
            <ul aria-label="Сохранённые книги с этой страницы">
              {saved.map(book => <li key={book.id}><Link to={`/knowledge/books/${book.id}`}>{book.title}</Link></li>)}
            </ul>
          )}
        </section>
      )}
    </div>
  );
}

export default function KnowledgePage() {
  const { status: authStatus, recovery } = useAuth();
  const [searchParams, setSearchParams] = useSearchParams();
  const mode = searchParams.get('tab') === 'articles' ? 'articles' : 'books';
  function setMode(next) {
    if (next === mode) return;
    setSearchParams((current) => {
      if (next === 'articles') current.set('tab', next);
      else current.delete('tab');
      return current;
    });
  }
  const [booksPage, setBooksPage] = useState(1);
  const [profileState, setProfileState] = useState({ status: 'loading', profile: null });
  const [addingBookId, setAddingBookId] = useState(null);
  const [addError, setAddError] = useState(null);
  const [isUploadOpen, setIsUploadOpen] = useState(false);
  const addPendingRef = useRef(false);

  const loadBooks = useCallback(
    page => getKnowledgeBooks(page, authStatus === 'authenticated'),
    [authStatus],
  );
  const { state: booksState, setState: setBooksState, reload: reloadBooks } = useCollection(
    loadBooks, booksPage, authStatus !== 'loading' && mode === 'books',
  );

  useEffect(() => {
    if (authStatus === 'loading') return undefined;
    if (authStatus !== 'authenticated') {
      setProfileState({ status: 'anonymous', profile: null });
      return undefined;
    }

    let isActive = true;
    setProfileState({ status: 'loading', profile: null });

    getKnowledgeProfile()
      .then((profile) => {
        if (isActive) setProfileState({ status: 'exists', profile });
      })
      .catch((error) => {
        if (!isActive) return;
        setProfileState({
          status: error.status === 404 ? 'missing' : 'error',
          profile: null,
        });
      });

    return () => {
      isActive = false;
    };
  }, [authStatus, recovery]);

  async function handleAddBook(bookId) {
    if (addPendingRef.current) return;

    addPendingRef.current = true;
    setAddingBookId(bookId);
    setAddError(null);

    try {
      await addBookToLibrary(bookId);
      setBooksState((current) => ({
        ...current,
        items: current.items.map((book) => (
          book.id === bookId ? { ...book, is_in_library: true } : book
        )),
      }));
    } catch {
      setAddError({
        bookId,
        message: 'Не удалось добавить книгу. Попробуйте ещё раз.',
      });
    } finally {
      addPendingRef.current = false;
      setAddingBookId(null);
    }
  }

  function handleBookUploaded(book) {
    if (mode === 'books' && book.visibility === 'public') return reloadBooks();
  }

  const uploadAction = profileState.status === 'exists' && (
    <button
      type="button"
      className="book-upload-trigger"
      onClick={() => setIsUploadOpen(true)}
    >
      Загрузить книгу
    </button>
  );

  return (
    <SiteLayout>
      <div className="knowledge-page">
        <header className="knowledge-header">
          <div className="container knowledge-header-content">
            <div
              className="knowledge-tabs"
              role="tablist"
              aria-label="Разделы базы знаний"
              onKeyDown={(event) => {
                if (!['ArrowRight', 'ArrowLeft', 'Home', 'End'].includes(event.key)) return;
                event.preventDefault();
                const books = event.key === 'Home' || (event.key !== 'End' && mode === 'articles');
                event.currentTarget.children[books ? 0 : 1].focus();
                setMode(books ? 'books' : 'articles');
              }}
            >
              <button
                type="button"
                role="tab"
                aria-selected={mode === 'books'}
                id="books-tab"
                tabIndex={mode === 'books' ? 0 : -1}
                aria-controls="knowledge-panel"
                onClick={() => setMode('books')}
              >
                Книги
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={mode === 'articles'}
                id="articles-tab"
                tabIndex={mode === 'articles' ? 0 : -1}
                aria-controls="knowledge-panel"
                onClick={() => setMode('articles')}
              >
                Статьи
              </button>
            </div>

            <div className="knowledge-title">
              <h1>{mode === 'articles' ? 'Статьи' : 'База знаний'}</h1>
            </div>
          </div>
        </header>

        <div className="container knowledge-content" role="tabpanel" id="knowledge-panel" aria-labelledby={`${mode}-tab`}>
          {mode === 'books' ? (
            <BooksView
              authStatus={authStatus}
              booksState={booksState}
              booksPage={booksPage}
              uploadAction={uploadAction}
              addingBookId={addingBookId}
              addError={addError}
              onAddBook={handleAddBook}
              onBooksPageChange={setBooksPage}
            />
          ) : (
            <ArticlesView
              profileState={profileState}
              onProfileChange={(profile) => setProfileState({ status: 'exists', profile })}
              uploadAction={uploadAction}
            />
          )}
        </div>
      </div>

      {isUploadOpen && profileState.status === 'exists' && (
        <BookUploadDialog
          onClose={() => setIsUploadOpen(false)}
          onUploaded={handleBookUploaded}
        />
      )}
    </SiteLayout>
  );
}
