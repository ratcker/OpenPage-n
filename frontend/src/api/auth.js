import { invalidResponse, request } from './client.js';

function post(path, body) {
  return request(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
}

export function login(email, password) {
  return post('/login/', { email, password });
}

export async function register(data) {
  const result = await post('/register/', data);
  if (typeof result?.email !== 'string' || !result.email.trim()) throw invalidResponse();
  return result;
}

export function verifyEmail(email, code) {
  return post('/verify-email/', { email, code });
}

export function logout() {
  return request('/logout/', { method: 'POST' });
}
