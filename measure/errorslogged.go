package measure

// NewErrorsLogged returns the counter errors_logged_total with the label event, for the
// lines an app logs at ERROR: slogx tells the name of each to its Options.Errors. It has the
// same name in every app, so one alert rule fits all. The names are constants of the code,
// and a line without one counts as "other", which is on the page at 0 from the start.
func NewErrorsLogged() *LabeledCounter {
	return NewLabeledCounter("errors_logged_total", "Lines the app logged at ERROR, by the name of the line.", UnitCount,
		[]string{"event"}, WithSeed([]string{"other"}))
}
