package reachapi

import (
	"maps"
	"net/http"
	"slices"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// What a save answers at a field, and what it warns of. Beside these, each reason of
// [httpserver.CertFilesError] is a code of its own, which [CertificateCode] names.
const (
	// CodeShutsPage: the page came through a proxy that would no longer be trusted.
	CodeShutsPage errcode.Code = "reach_shuts_this_page"
	// CodeCertificateByName: the page was opened by a name of the certificate, which would
	// be gone.
	CodeCertificateByName errcode.Code = "reach_certificate_needs_number"
	// CodeAddressesUnread: the machine's own addresses cannot be read now.
	CodeAddressesUnread errcode.Code = "reach_addresses_unread"
	// CodeGateway warns that a trusted proxy is the machine's own gateway.
	CodeGateway errcode.Code = "reach_gateway_trusted"
)

// certificateSays is what to do about each reason.
var certificateSays = map[httpserver.CertFilesReason]string{
	httpserver.CertFilesHalf:        "Enter both files, the certificate and its key, or none.",
	httpserver.CertFilesBadPath:     "Enter the full path, which begins with a slash.",
	httpserver.CertFilesMissing:     "Look whether the file is there and whether its folder is mounted into the app.",
	httpserver.CertFilesLinkBroken:  "It is a link that leads out of what is mounted. Mount the whole folder, for certbot /etc/letsencrypt.",
	httpserver.CertFilesUnreadable:  "Let the app read the file. It is no larger than 1 MiB, and a share has to answer within ten seconds.",
	httpserver.CertFilesMalformed:   "Choose a file in PEM form that holds the certificate, or a key without a password.",
	httpserver.CertFilesMismatch:    "Choose the key that belongs to this certificate. For certbot these are fullchain.pem and privkey.pem.",
	httpserver.CertFilesExpired:     "Let the program that renews the certificate run, and save again.",
	httpserver.CertFilesNotYetValid: "Look whether the clock of the machine is right.",
	httpserver.CertFilesNoHostName:  "Choose a certificate that names the app's address.",
}

// CertificateCode is the code a save answers with for r, such as "certificate_mismatch".
func CertificateCode(r httpserver.CertFilesReason) errcode.Code {
	return errcode.Code("certificate_" + r.String())
}

// codes are those a save can answer with beside the shared ones of a field.
func codes() []errcode.Code {
	return append(slices.Sorted(maps.Keys(certificateCodes())), CodeShutsPage, CodeCertificateByName, CodeAddressesUnread)
}

// certificateCodes is certificateSays by its codes.
func certificateCodes() map[errcode.Code]string {
	out := make(map[errcode.Code]string, len(certificateSays))
	for r, say := range certificateSays {
		out[CertificateCode(r)] = say
	}
	return out
}

// Specs are the codes of the section for the catalog of the app's table.
func Specs() map[errcode.Code]httpwire.Spec {
	says := map[errcode.Code]string{
		CodeShutsPage:         "Keep the proxy that this page came through, or open the app by its number in your network and remove it there.",
		CodeCertificateByName: "Open the app by its number in your network, and remove the certificate there. A browser that knows this name does not accept the app's own.",
		CodeAddressesUnread:   "The app cannot read the addresses of its machine at the moment. Try again.",
		CodeGateway:           "This is the address of your machine's own gateway. Trust it only when the proxy runs on the machine itself: whoever reaches the app through it can claim any address.",
	}
	maps.Copy(says, certificateCodes())
	out := make(map[errcode.Code]httpwire.Spec, len(says))
	for code, say := range says {
		out[code] = httpwire.Spec{Status: http.StatusUnprocessableEntity, NoEffect: true, Remediation: say}
	}
	return out
}
