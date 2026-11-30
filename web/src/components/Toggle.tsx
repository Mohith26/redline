export function Toggle({ on, onChange, label, disabled }: { on: boolean; onChange: (v: boolean) => void; label: string; disabled?: boolean }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={on}
      aria-disabled={disabled}
      className={`toggle ${on ? 'on' : ''} ${disabled ? 'disabled' : ''}`}
      style={{ border: 0, background: 'transparent', padding: 0 }}
      onClick={() => !disabled && onChange(!on)}
      title={disabled ? 'not recorded for this run' : undefined}
    >
      <span className="track" />
      {label}
    </button>
  );
}
