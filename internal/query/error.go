package query

// ErrorKind says which rule a query broke.
type ErrorKind uint8

const (
	ErrSyntax ErrorKind = iota
	ErrLimit
	ErrUnknownField
	ErrOperator
	ErrValue
	ErrFunction
)

// Error is a refused query. Offset and Length count code points of the input.
type Error struct {
	Kind           ErrorKind
	Offset, Length int
	Message        string
}

func (e *Error) Error() string { return e.Message }
