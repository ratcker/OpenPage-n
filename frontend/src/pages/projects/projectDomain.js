import { toUnicode } from 'punycode/punycode.es6.js';

export function displayDomain(domain) {
  try {
    return toUnicode(domain);
  } catch {
    return domain;
  }
}

export function previewAddress(subdomain) {
  const label = displayDomain(subdomain.trim().toLowerCase());
  if (!/^[\p{L}\p{N}\p{M}-]+$/u.test(label) || label.startsWith('xn--') || label.startsWith('-') || label.endsWith('-')) {
    return '';
  }
  return `https://${label}.опенпейч.рф`;
}
