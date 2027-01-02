// SPDX-License-Identifier: Apache-2.0

package artifacts3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// AWS Signature Version 4, which every S3-compatible storage takes: in the header of
// a request of the daemon's own, and in the query of a link.

const (
	algorithm  = "AWS4-HMAC-SHA256"
	amzTime    = "20060102T150405Z"
	dateHeader = "X-Amz-Date"
	sumHeader  = "X-Amz-Content-Sha256"
	// unsigned stands for the digest of the body in a link, which has none.
	unsigned = "UNSIGNED-PAYLOAD"
)

// signer signs for one pair of keys in one region.
type signer struct{ keyID, secret, region string }

// header signs r, whose body has the digest sum, with every header it has by now.
func (s signer) header(r *http.Request, sum string, now time.Time) {
	r.Header.Set(dateHeader, now.UTC().Format(amzTime))
	r.Header.Set(sumHeader, sum)
	names, lines := []string{"host"}, map[string]string{"host": r.URL.Host}
	for name, values := range r.Header {
		name = strings.ToLower(name)
		names, lines[name] = append(names, name), strings.TrimSpace(strings.Join(values, ","))
	}
	slices.Sort(names)
	var headers strings.Builder
	for _, name := range names {
		headers.WriteString(name + ":" + lines[name] + "\n")
	}
	signed := strings.Join(names, ";")
	sig := s.signature(r.Method, r.URL, headers.String(), signed, sum, now)
	r.Header.Set("Authorization", algorithm+" Credential="+s.keyID+"/"+s.scope(now)+", SignedHeaders="+signed+", Signature="+sig)
}

// link returns u as a link to GET it with the parameters q, for a time in whole
// seconds from now on.
func (s signer) link(u url.URL, q url.Values, now time.Time, seconds int64) string {
	q.Set("X-Amz-Algorithm", algorithm)
	q.Set("X-Amz-Credential", s.keyID+"/"+s.scope(now))
	q.Set("X-Amz-Date", now.UTC().Format(amzTime))
	q.Set("X-Amz-Expires", strconv.FormatInt(seconds, 10))
	q.Set("X-Amz-SignedHeaders", "host")
	u.RawQuery = encode(q)
	sig := s.signature(http.MethodGet, &u, "host:"+u.Host+"\n", "host", unsigned, now)
	u.RawQuery += "&X-Amz-Signature=" + sig
	return u.String()
}

// encode is q sorted and escaped as the signature wants it: a space is %20.
func encode(q url.Values) string { return strings.ReplaceAll(q.Encode(), "+", "%20") }

func (s signer) scope(now time.Time) string {
	return now.UTC().Format("20060102") + "/" + s.region + "/s3/aws4_request"
}

func (s signer) signature(method string, u *url.URL, headers, signed, sum string, now time.Time) string {
	canonical := sha256.Sum256([]byte(strings.Join([]string{method, u.EscapedPath(), u.RawQuery, headers, signed, sum}, "\n")))
	key := []byte("AWS4" + s.secret)
	for _, part := range strings.Split(s.scope(now), "/") {
		key = mac(key, part)
	}
	return hex.EncodeToString(mac(key, strings.Join([]string{algorithm, now.UTC().Format(amzTime), s.scope(now), hex.EncodeToString(canonical[:])}, "\n")))
}

func mac(key []byte, text string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(text))
	return m.Sum(nil)
}
