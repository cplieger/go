package toast

import (
	"encoding/base64"
	"encoding/binary"

	"github.com/cplieger/go/core/sealed"
)

// labelTopic keys the push Topic to the install's own sealer, so a push
// service cannot match a Topic to a known subject or link two installs'.
const labelTopic sealed.Label = "toast/topic"

// topicBytes is the MAC's length a Topic keeps: 24 bytes are 32 base64url
// characters, RFC 8030 section 5.4's limit.
const topicBytes = 24

// topic answers the push Topic of subject for one subscription, so a newer
// push about the subject replaces one the push service has not delivered.
func (s *Service) topic(subject, subscription string) (string, error) {
	msg := binary.BigEndian.AppendUint32(nil, uint32(len(subject))) //nolint:gosec // G115: a subject is at most 128 bytes
	msg = append(append(msg, subject...), subscription...)
	_, tag, err := s.cfg.Sealer.MAC(labelTopic, msg)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(tag[:topicBytes]), nil
}
