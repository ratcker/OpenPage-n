import { StrictMode } from 'react';
import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';

import AppBoundary from '../AppBoundary.jsx';
import ReaderBoundary from '../pages/knowledge/reader/ReaderBoundary.jsx';
import { MemoryRouter } from 'react-router-dom';

function BrokenPage() {
  throw new Error('private-address?token=secret');
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it('оставляет безопасный экран восстановления и пишет одну запись даже в StrictMode', () => {
  const log = vi.spyOn(console, 'error').mockImplementation(() => {});
  const view = render(<StrictMode><AppBoundary><BrokenPage /></AppBoundary></StrictMode>, {
    onCaughtError: () => {},
  });
  expect(screen.getByRole('alert')).not.toHaveTextContent(/private|secret/);
  expect(screen.getByRole('button', { name: 'Перезагрузить' })).toBeEnabled();
  expect(screen.getByRole('link', { name: 'В хаб' })).toHaveAttribute('href', '/hub');
  view.rerender(<StrictMode><AppBoundary><BrokenPage /></AppBoundary></StrictMode>);
  expect(log).toHaveBeenCalledExactlyOnceWith({
    component: 'frontend', section: 'other', event: 'app_error',
  });
});

it('не дублирует ошибку, которую уже обработала читалка', () => {
  const log = vi.spyOn(console, 'error').mockImplementation(() => {});
  render(
    <AppBoundary>
      <MemoryRouter><ReaderBoundary><BrokenPage /></ReaderBoundary></MemoryRouter>
    </AppBoundary>,
    { onCaughtError: () => {} },
  );
  expect(screen.getByRole('alert')).toHaveTextContent('Не удалось запустить читалку');
  expect(log).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ event: 'reader_error' }));
});
