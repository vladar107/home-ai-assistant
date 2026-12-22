package google

import "errors"

type Product string

const (
	ProductMail     Product = "mail"
	ProductCalendar Product = "calendar"
)

// ID is Google's stable subject id.
type Account struct {
	ID      string
	Address string
}

var ErrNotConnected = errors.New("the Google account is not connected")
