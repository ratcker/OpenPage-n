import { Component } from 'react';

import { logError } from './logging.js';

export default class AppBoundary extends Component {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  componentDidCatch() {
    logError('app_error');
  }

  render() {
    if (!this.state.failed) return this.props.children;

    // Маршрутизатор тоже может быть недоступен. Перезагружаем только по выбору пользователя.
    return (
      <main className="reader-state reader-error-state" role="alert">
        <h1>Не удалось отобразить страницу.</h1>
        <p>Попробуйте открыть её заново или вернитесь в хаб.</p>
        <div>
          <button type="button" onClick={() => window.location.reload()}>Перезагрузить</button>
          <a href="/hub">В хаб</a>
        </div>
      </main>
    );
  }
}
