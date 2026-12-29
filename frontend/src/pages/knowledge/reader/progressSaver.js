import { getSessionVersion } from '../../../api/client.js';
import { updateKnowledgeProgress } from '../../../api/knowledge.js';

const SAVE_DELAY = 5000;

function sameLocation(first, second) {
  const a = first?.reading_location;
  const b = second?.reading_location;
  if (!a || a.type !== b?.type) return false;
  return a.type === 'pdf' ? a.page === b.page : a.location === b.location;
}

// Один экземпляр на открытую книгу. Не отправляем два PATCH одновременно:
// медленный ответ предыдущей страницы не должен затереть новую закладку.
export default function createProgressSaver(bookId, initial, onStatus) {
  const session = getSessionVersion();
  let saved = initial;
  let latest = initial;
  let timer;
  let writing = false;
  let queued = false;

  async function flush() {
    clearTimeout(timer);
    if (session !== getSessionVersion()) return;
    if (writing) {
      queued = true;
      return;
    }
    const position = latest;
    if (!position || sameLocation(saved, position)) return;
    writing = true;
    try {
      await updateKnowledgeProgress(bookId, position);
      saved = position;
      if (sameLocation(latest, position)) onStatus('idle');
    } catch {
      if (sameLocation(latest, position)) onStatus('error');
    } finally {
      writing = false;
      if (queued) {
        queued = false;
        if (!sameLocation(latest, position)) flush();
      }
    }
  }

  function schedule(position) {
    clearTimeout(timer);
    latest = position;
    queued = false;
    onStatus('idle');
    if (!writing && sameLocation(saved, latest)) return;
    timer = setTimeout(flush, SAVE_DELAY);
  }

  return { schedule, flush };
}
