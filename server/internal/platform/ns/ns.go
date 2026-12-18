// Package ns builds every middleware name that depends on the dev namespace YT_NS (docs/conventions.md §13).
// No other code may concatenate a namespace into a name. An empty namespace (CI, production) gives the plain name.
package ns

import "strings"

// NS is a validated namespace ("" = none). Validate with config.ValidNS before converting.
type NS string

// Database returns the PostgreSQL database name: yt_<ns>, or base when the namespace is empty.
func (n NS) Database(base string) string {
	if n == "" {
		return base
	}
	return "yt_" + string(n)
}

// RedisKey joins parts into a key: yt:<ns>:<parts...> (or yt:<parts...>). Callers pass the parts without the "yt" prefix.
func (n NS) RedisKey(parts ...string) string {
	p := []string{"yt"}
	if n != "" {
		p = append(p, string(n))
	}
	return strings.Join(append(p, parts...), ":")
}

// Topic returns the Kafka topic name: <ns>.<topic>.
func (n NS) Topic(topic string) string { return n.dot(topic) }

// Group returns the Kafka consumer group: <ns>.<group>.
func (n NS) Group(group string) string { return n.dot(group) }

// Index returns the Elasticsearch index name: <ns>_<index>.
func (n NS) Index(index string) string {
	if n == "" {
		return index
	}
	return string(n) + "_" + index
}

// Bucket returns the MinIO bucket name: <ns>-<bucket>.
func (n NS) Bucket(bucket string) string {
	if n == "" {
		return bucket
	}
	return string(n) + "-" + bucket
}

func (n NS) dot(s string) string {
	if n == "" {
		return s
	}
	return string(n) + "." + s
}
