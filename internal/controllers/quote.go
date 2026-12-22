package controllers

import (
	"encoding/json"
	"math/rand"
	"net/http"
)

// Quote represents a stoic quote displayed on the HTTPS block page.
type Quote struct {
	Quote  string `json:"quote"`
	Author string `json:"author"`
}

// QuoteController defines the interface for quote operations.
type QuoteController interface {
	Random(w http.ResponseWriter, r *http.Request)
	RandomQuote() Quote
}

// quoteController implements the QuoteController interface
type quoteController struct{}

// NewQuoteController creates a new QuoteController instance
func NewQuoteController() QuoteController {
	return &quoteController{}
}

// quotes contains a collection of stoic quotes
var quotes = []Quote{
	{
		Quote:  "You become what you give your attention to.",
		Author: "Epictetus",
	},
	{
		Quote:  "Progress is not achieved by luck or accident, but by working on yourself daily.",
		Author: "Epictetus",
	},
	{
		Quote:  "No man is free who is not master of himself.",
		Author: "Epictetus",
	},
	{
		Quote:  "Stop allowing your mind to be a slave, to be jerked about.",
		Author: "Marcus Aurelius",
	},
	{
		Quote:  "Most powerful is he who has himself in his own power.",
		Author: "Seneca",
	},
	{
		Quote:  "He who conquers himself conquers all.",
		Author: "Epictetus",
	},
	{
		Quote:  "Life is long if you know how to use it.",
		Author: "Seneca",
	},
	{
		Quote:  "I do what is mine to do, the rest does not disturb me.",
		Author: "Marcus Aurelius",
	},
	{
		Quote:  "The present is all we have to live in. Or to lose.",
		Author: "Marcus Aurelius",
	},
}

// RandomQuote returns a random stoic quote.
func (qc *quoteController) RandomQuote() Quote {
	return quotes[rand.Intn(len(quotes))]
}

func (qc *quoteController) Random(w http.ResponseWriter, r *http.Request) {
	json.NewEncoder(w).Encode(qc.RandomQuote())
}
