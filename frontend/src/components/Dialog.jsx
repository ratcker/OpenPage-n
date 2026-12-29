import { useEffect, useLayoutEffect, useRef, useState } from 'react';

const controls = 'button:enabled, input:enabled:not([type="hidden"]), select:enabled, textarea:enabled, a[href]';

export default function Dialog({ onClose, busy, returnFocus, ...props }) {
  const ref = useRef(null);
  const [opener] = useState(() => returnFocus?.current ?? document.activeElement);

  useLayoutEffect(() => {
    const dialog = ref.current;
    function focusInside() {
      const first = dialog.querySelector('[data-initial-focus]:enabled, input:enabled');
      (first ?? dialog.querySelector(controls) ?? dialog).focus();
    }

    function handleFocus(event) {
      if (!dialog.contains(event.target)) focusInside();
    }

    function handleKey(event) {
      if (event.defaultPrevented) return;
      if (event.key === 'Escape') {
        event.preventDefault();
        if (!busy) onClose();
        return;
      }
      if (event.key !== 'Tab') return;

      // Во время отправки все кнопки могут стать недоступными.
      const fields = [...dialog.querySelectorAll(controls)].filter(
        field => field.tabIndex >= 0 && !field.closest('[hidden], [inert]'),
      );
      const first = fields[0];
      const last = fields.at(-1);
      const active = document.activeElement;
      if (!fields.includes(active) || active === (event.shiftKey ? first : last)) {
        event.preventDefault();
        ((event.shiftKey ? last : first) ?? dialog).focus();
      }
    }

    if (!dialog.contains(document.activeElement) || document.activeElement === dialog) focusInside();
    document.addEventListener('keydown', handleKey);
    document.addEventListener('focusin', handleFocus);
    return () => {
      document.removeEventListener('keydown', handleKey);
      document.removeEventListener('focusin', handleFocus);
    };
  }, [busy, onClose]);

  useEffect(() => () => {
    // К этому моменту React уже снял inert с содержимого страницы.
    if (opener?.isConnected) opener.focus({ preventScroll: true });
  }, [opener]);

  return <section {...props} ref={ref} role="dialog" aria-modal="true" tabIndex={-1} />;
}
