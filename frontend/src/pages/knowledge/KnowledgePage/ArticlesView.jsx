import { useState } from 'react';
import { Link } from 'react-router-dom';

import { getKnowledgeArticles, getMyKnowledgeArticles } from '../../../api/knowledge.js';
import ArticleCollection from '../ArticleCollection.jsx';
import AuthorProfile from '../AuthorProfile/AuthorProfile.jsx';
import AuthorProfileDialog from '../AuthorProfileDialog/AuthorProfileDialog.jsx';
import useCollection from '../useCollection.js';

export default function ArticlesView({ profileState, onProfileChange, uploadAction }) {
  const [dialogMode, setDialogMode] = useState(null);
  const [page, setPage] = useState(1);
  const [myPage, setMyPage] = useState(1);
  const hasProfile = profileState.status === 'exists';

  const { state: articlesState } = useCollection(getKnowledgeArticles, page);
  const { state: myArticlesState } = useCollection(getMyKnowledgeArticles, myPage, hasProfile);

  return (
    <div className={`articles-layout${hasProfile ? ' articles-layout-with-personal' : ''}`}>
      <aside className="articles-workspace">
        <AuthorProfile
          state={profileState}
          onCreate={() => setDialogMode('create')}
          onEdit={() => setDialogMode('edit')}
          uploadAction={uploadAction}
        />
        {dialogMode && (
          <AuthorProfileDialog
            mode={dialogMode}
            profile={profileState.profile}
            onClose={() => setDialogMode(null)}
            onChanged={onProfileChange}
            onSaved={(profile) => {
              onProfileChange(profile);
              setDialogMode(null);
            }}
          />
        )}
        {hasProfile && (
          <ArticleCollection
            className="articles-catalog my-articles"
            id="my-articles-title"
            title="Ваши статьи"
            action={(
              <Link className="article-create-link" to="/knowledge/articles/new">
                Написать статью
              </Link>
            )}
            state={myArticlesState}
            page={myPage}
            emptyTitle="У вас пока нет статей."
            emptyDescription="Создайте первый материал — приватный или публичный."
            errorTitle="Не удалось загрузить ваши статьи."
            onPageChange={setMyPage}
          />
        )}
      </aside>

      <ArticleCollection
        className="articles-catalog"
        id="articles-title"
        title="Все статьи"
        state={articlesState}
        page={page}
        emptyTitle="Публичных статей пока нет."
        emptyDescription="Здесь появятся новые тексты авторов Базы знаний."
        errorTitle="Не удалось загрузить статьи."
        onPageChange={setPage}
      />
    </div>
  );
}
