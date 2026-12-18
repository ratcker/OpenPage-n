import { Component } from 'react';
import { Link } from 'react-router-dom';

// При обновлении приложения открытая вкладка может запросить уже удалённый JS-модуль.
export default class ReaderBoundary extends Component {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    if (!this.state.failed) return this.props.children;
    return (
      <main className="reader-state reader-error-state" role="alert">
        <h1>Не удалось запустить читалку.</h1>
        <p>Возможно, приложение обновилось. Перезагрузите страницу, чтобы снова открыть книгу.</p>
        <div>
          <button type="button" onClick={() => window.location.reload()}>Перезагрузить</button>
          <Link to="/knowledge">Назад</Link>
        </div>
      </main>
    );
  }
}
