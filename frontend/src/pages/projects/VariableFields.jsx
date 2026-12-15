import { useRef, useState } from 'react';

export default function VariableFields({ name, secret, errorIndex, errorId, onEdit }) {
  const [rows, setRows] = useState([]);
  const nextId = useRef(0);
  const addButton = useRef(null);
  const noun = secret ? 'секрет' : 'переменная';

  function addRow() {
    const id = nextId.current++;
    setRows((current) => [...current, id]);
  }

  function removeRow(id) {
    onEdit();
    setRows((current) => current.filter((row) => row !== id));
    addButton.current.focus();
  }

  return (
    <section className="projects-panel">
      <h2>{secret ? 'Секреты' : 'Переменные окружения'}</h2>
      {rows.map((id, index) => (
        <div className="project-variable-row" key={id}>
          <label>
            <span>Ключ</span>
            <input
              name={`${name}_key`}
              aria-label={`Ключ (${noun} ${index + 1})`}
              aria-invalid={index === errorIndex || undefined}
              aria-describedby={index === errorIndex ? errorId : undefined}
              onChange={onEdit}
              autoFocus
              autoComplete="off"
              spellCheck={false}
            />
          </label>
          <label>
            <span>Значение</span>
            <input
              name={`${name}_value`}
              type={secret ? 'password' : 'text'}
              aria-label={`Значение (${noun} ${index + 1})`}
              autoComplete={secret ? 'new-password' : 'off'}
              spellCheck={false}
            />
          </label>
          <button
            type="button"
            className="projects-button"
            aria-label={`Убрать (${noun} ${index + 1})`}
            onClick={() => removeRow(id)}
          >
            Убрать
          </button>
        </div>
      ))}
      <button ref={addButton} type="button" className="projects-button" onClick={addRow}>
        {secret ? 'Добавить секрет' : 'Добавить переменную'}
      </button>
    </section>
  );
}
