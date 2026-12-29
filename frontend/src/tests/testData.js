export const mockUser = { name: 'Анна', email: 'anna@example.ru' };
export const mockSession = { access: 'access-token', user: mockUser };

// Тест сам выбирает момент ответа сервера, без таймеров и случайных задержек.
export function deferred() {
  let resolve;
  const promise = new Promise((done) => { resolve = done; });
  return { promise, resolve };
}

export function jsonResponse(data, status = 200) {
  return new Response(JSON.stringify(data), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}
