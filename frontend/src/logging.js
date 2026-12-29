// В адресе страницы и тексте исключения могут быть личные данные и временные ссылки.
// Для поиска сбоя достаточно раздела, типа события и идентификатора запроса к API.
export function logError(event, response) {
  const section = location.pathname.match(/^\/(hub|login|profile|projects|knowledge)(?:\/|$)/)?.[1];
  const entry = { component: 'frontend', event, section: section ?? 'other' };

  if (response) {
    entry.status = response.status;
    const id = response.headers.get('X-Request-ID');
    if (/^(?:[\da-f]{32}|[\da-f]{8}-(?:[\da-f]{4}-){3}[\da-f]{12})$/i.test(id)) {
      entry.request_id = id;
    }
  }

  console.error(entry);
}
