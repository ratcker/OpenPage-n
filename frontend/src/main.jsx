import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';

import App from './App.jsx';
import AppBoundary from './AppBoundary.jsx';
import AuthProvider from './auth/AuthProvider.jsx';
import { logError } from './logging.js';
import './styles/index.css';

window.addEventListener('error', () => logError('uncaught_error'));
window.addEventListener('unhandledrejection', () => logError('unhandled_rejection'));

createRoot(document.getElementById('root'), {
  // Границы ошибок сами пишут одно событие без исходного исключения и стека.
  onCaughtError: () => {},
}).render(
  <StrictMode>
    <AppBoundary>
      <BrowserRouter>
        <AuthProvider>
          <App />
        </AuthProvider>
      </BrowserRouter>
    </AppBoundary>
  </StrictMode>,
);
