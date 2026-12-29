import { useState } from 'react';

export default function ThemeToggle() {
  const [light, setLight] = useState(document.documentElement.dataset.palette === 'sage');
  function toggleTheme() {
    const palette = light ? 'graphite' : 'sage';
    document.documentElement.dataset.palette = palette;
    document.querySelector('meta[name="theme-color"]')?.setAttribute('content', light ? '#26282b' : '#f0f5ee');
    try {
      localStorage.setItem('openpage.stroke-final-theme', palette);
    } catch {
      // Без доступа к хранилищу тема действует до перезагрузки страницы.
    }
    setLight(!light);
  }

  const label = light ? 'Тёмная тема' : 'Светлая тема';
  return (
    <button className="theme-toggle" type="button" aria-label={label} title={label} onClick={toggleTheme}>
      <svg viewBox="0 0 24 24" aria-hidden="true">
        {light ? (
          <path d="M20.5 14A9 9 0 0 1 10 3.5 9 9 0 1 0 20.5 14Z" />
        ) : (
          <>
            <circle cx="12" cy="12" r="4.25" />
            <path d="M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.5 1.5m11 11L19 19M5 19l1.5-1.5m11-11L19 5" />
          </>
        )}
      </svg>
    </button>
  );
}
