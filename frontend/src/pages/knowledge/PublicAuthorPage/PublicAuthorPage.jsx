import { useCallback, useEffect, useState } from 'react';
import { Link, useParams } from 'react-router-dom';

import {
  getKnowledgeAuthor,
  getKnowledgeAuthorArticles,
  getKnowledgeAuthorBooks,
} from '../../../api/knowledge.js';
import SiteLayout from '../../../components/SiteLayout.jsx';
import { ProfileAvatar } from '../AuthorProfile/AuthorProfile.jsx';
import ArticleCollection from '../ArticleCollection.jsx';
import BookCollection from '../BookCollection/BookCollection.jsx';
import useCollection from '../useCollection.js';

const initialAuthorState = { status: 'loading', author: null };

export default function PublicAuthorPage() {
  const { publicId } = useParams();
  const [authorState, setAuthorState] = useState(initialAuthorState);
  const [booksPage, setBooksPage] = useState(1);
  const [articlesPage, setArticlesPage] = useState(1);

  useEffect(() => {
    let isActive = true;
    setAuthorState(initialAuthorState);

    getKnowledgeAuthor(publicId)
      .then((author) => {
        if (isActive) setAuthorState({ status: 'success', author });
      })
      .catch((error) => {
        if (!isActive) return;
        setAuthorState({
          status: error.status === 404 ? 'not-found' : 'error',
          author: null,
        });
      });

    return () => {
      isActive = false;
    };
  }, [publicId]);

  const loadBooks = useCallback(page => getKnowledgeAuthorBooks(publicId, page), [publicId]);
  const loadArticles = useCallback(page => getKnowledgeAuthorArticles(publicId, page), [publicId]);
  const { state: booksState } = useCollection(loadBooks, booksPage);
  const { state: articlesState } = useCollection(loadArticles, articlesPage);

  let authorContent;
  if (authorState.status === 'loading') {
    authorContent = (
      <div className="public-author-state" role="status">
        Загружаем профиль автора…
      </div>
    );
  } else if (authorState.status === 'not-found') {
    authorContent = (
      <div className="public-author-state" role="alert">
        <h1>Автор не найден</h1>
        <p>Возможно, профиль был указан неверно.</p>
      </div>
    );
  } else if (authorState.status === 'error') {
    authorContent = (
      <div className="public-author-state" role="alert">
        <h1>Не удалось загрузить профиль</h1>
        <p>Попробуйте открыть страницу немного позже.</p>
      </div>
    );
  } else {
    const { author } = authorState;
    authorContent = (
      <header className="public-author-hero">
        <ProfileAvatar profile={author} />
        <div>
          <p className="section-kicker">Автор Базы знаний</p>
          <h1>{author.display_name}</h1>
          {author.bio && <p>{author.bio}</p>}
        </div>
      </header>
    );
  }

  return (
    <SiteLayout>
      <div className="knowledge-page public-author-page">
        <div className="container public-author-content">
          <Link className="public-author-back" to="/knowledge">← База знаний</Link>
          {authorContent}

          {authorState.status === 'success' && (
            <>
              <BookCollection
                id="author-books-title"
                title="Публичные книги"
                state={booksState}
                page={booksPage}
                onPageChange={setBooksPage}
                paginationLabel="Страницы книг автора"
                emptyTitle="У автора пока нет публичных книг."
                errorTitle="Не удалось загрузить книги автора."
              />
              <ArticleCollection
                id="author-articles-title"
                className="author-articles"
                title="Публичные статьи"
                state={articlesState}
                page={articlesPage}
                onPageChange={setArticlesPage}
                paginationLabel="Страницы статей автора"
                emptyTitle="У автора пока нет публичных статей."
                errorTitle="Не удалось загрузить статьи автора."
              />
            </>
          )}
        </div>
      </div>
    </SiteLayout>
  );
}
