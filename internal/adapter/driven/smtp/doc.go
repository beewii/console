// Package smtp sends informational account-access email through a configured
// SMTP server. It never logs recipients or message bodies. The subject and
// body come from the internal/i18n catalogs through the configured printer, in
// the deployment's default language.
package smtp
