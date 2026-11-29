// Package charger decides the use cases an EVSE entity announces and the
// readings and server features those use cases and its admitted operations attach.
//
// A charger lens that is not admitted announces nothing. An EV actor
// announces nothing. Monitoring of Power Consumption is announced for a
// reported total, a successful same-cut member sum, another admitted
// measurement of the charger table, or the free-text total name. Phase text
// alone does not fill the total. A total that was not reported is that member
// sum, marked calculated. A withheld sum stays the named total loss. The
// free-text total name does not register the use case and does not hide that
// loss when no total row is served. A later cut drops a measurement it does
// not serve and keeps the measurement feature. A failed delete notify is
// reported and retried, and the readings that remain are refreshed on that
// cut. A measurement added while that delete is pending does not reuse its id or
// the omitted row's electrical parameter id.
// A cut that no longer announces
// power monitoring withdraws that table and leaves an admitted current
// operation's electrical connection and load control in place. An unknown or
// unrecognized fault leaves the commissioning state unset. A lifetime counter
// is served in watt-hours, and a quotient that does not terminate is the
// finest scaled number that fits. Phase readings that share a scope and phase
// are all served when the connectors differ or the values differ. Equal
// samples of one identity stay one row, and the first reading keeps its key
// when a different value appears. The
// connector is escaped so a row suffix cannot spell another connector. A
// tagged reading does not change the key of an untagged reading. Monitoring
// of Power Consumption advertises a scenario only when a row for it is served.
// EVSE Commissioning and Configuration advertises manufacturer data only when
// the EVSE already has device classification. It is announced for the operating
// state or an admitted fault status. A rejected server feature withdraws only the use
// case or the operation that needs it. An admitted allocated-current
// operation is recognized. A consumption limit is not refused.
package charger
