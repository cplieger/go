import type { ErrorEnvelope } from "./envelope.js";

/** One refused control's error, the shape `reportErrors` in `@cplieger/ui/form` takes for a field. */
export interface FormFieldError<C> {
  readonly field: C;
  /** Every sentence the envelope gave for this control, in its order, joined by spaces. */
  readonly message: string;
}

/** An error the form shows as a whole, in its summary or notice. */
export interface FormWideError {
  readonly message: string;
}

/** A refusal as a form shows it. */
export interface FormErrors<C> {
  /** The input to `reportErrors`: one entry per control, in the order the envelope first names it. */
  readonly errors: readonly (FormFieldError<C> | FormWideError)[];
  readonly message: string;
  /** What the user can do next; show it with the summary. */
  readonly remediation: string;
  /** The refusal's request id, for the user to quote when they report it. */
  readonly requestId: string;
}

/**
 * Maps a decoded refusal onto a form. `lookup` answers the control for a field path (`items[1].key`),
 * or `undefined` for a path the form has no control for, whose sentence becomes a form-wide error. A
 * refusal naming no field is one form-wide error, the envelope's `message`.
 */
export function formErrors<C>(
  env: ErrorEnvelope,
  lookup: (path: string) => C | undefined,
): FormErrors<C> {
  const fields = env.fields ?? [];
  const errors: (FormFieldError<C> | FormWideError)[] = [];
  // reportErrors writes one error element per control, so a later entry for the same control
  // would replace the earlier sentence.
  const byControl = new Map<C, { field: C; message: string }>();
  for (const f of fields) {
    const field = lookup(f.path);
    if (field === undefined) {
      errors.push({ message: f.message });
      continue;
    }
    const seen = byControl.get(field);
    if (seen === undefined) {
      const entry = { field, message: f.message };
      byControl.set(field, entry);
      errors.push(entry);
    } else {
      seen.message = `${seen.message} ${f.message}`;
    }
  }
  if (fields.length === 0) {
    errors.push({ message: env.message });
  }
  return { errors, message: env.message, remediation: env.remediation, requestId: env.request_id };
}
