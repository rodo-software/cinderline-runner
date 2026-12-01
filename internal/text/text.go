// Package text gives a sentence the runner composes for a person its code
// and values, which the app makes the sentence from in the reader's language
// (TextCode and TextValues in docs/runner-api/openapi.yaml). The English
// text stays as it is, as the app's fallback and the runner's own log
// (decision 2026-12-01-runner-text-codes).
package text

// Values are a code's values by name: strings and numbers. A tool's output,
// the forge's words or a log is a value as it is, never a code.
type Values = map[string]any

// Coded is a code and its values; Code "" is none.
type Coded struct {
	Code   string
	Values Values
}

// Error is an error whose text is the sentence of its code. It unwraps to
// the error it carries, so errors.Is and errors.As see through it.
type Error struct {
	Coded
	err error
}

// Wrap is err, whose text is the sentence of code with values.
func Wrap(err error, code string, values Values) error {
	return &Error{Coded{code, values}, err}
}

func (e *Error) Error() string { return e.err.Error() }
func (e *Error) Unwrap() error { return e.err }

// Of is err's code and values, when err itself is an *Error; none when it is
// not, or only wraps one: then the text says more than the code.
func Of(err error) Coded {
	if e, ok := err.(*Error); ok {
		return e.Coded
	}
	return Coded{}
}
