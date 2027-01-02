package reachapi

import (
	"maps"
	"slices"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// What a save answers at a field, and what it warns of. Beside these, each reason of
// [httpserver.CertFilesError] is a code of its own, which [CertificateCode] names.
const (
	// CodeShutsPage: the page came through a proxy that would no longer be trusted, or from
	// an address that would be one.
	CodeShutsPage errcode.Code = "reach_shuts_this_page"
	// CodeCertificateByName: the page was opened by a name of the certificate, which would
	// be gone.
	CodeCertificateByName errcode.Code = "reach_certificate_needs_number"
	// CodeAddressesUnread: the machine's own addresses cannot be read now.
	CodeAddressesUnread errcode.Code = "reach_addresses_unread"
	// CodeGateway warns that a new proxy is an address of the machine itself or of its
	// gateway.
	CodeGateway errcode.Code = "reach_gateway_trusted"
	// CodeNetwork warns that a new proxy is a whole network.
	CodeNetwork errcode.Code = "reach_network_trusted"
)

// certificateSays is what to do about each reason.
var certificateSays = map[httpserver.CertFilesReason]string{
	httpserver.CertFilesHalf:        "Enter both files, the certificate and its key, or none.",
	httpserver.CertFilesBadPath:     "Enter the full path, which begins with a slash and has no .. in it.",
	httpserver.CertFilesMissing:     "Look whether the file is there and whether its folder is mounted into the app.",
	httpserver.CertFilesLinkBroken:  "It is a link to a file that the app cannot find. Mount the whole folder, for certbot /etc/letsencrypt.",
	httpserver.CertFilesUnreadable:  "The app cannot read it. Look whether the app may read the file, whether it is a file of 1 MiB at most, and whether its share answers within ten seconds.",
	httpserver.CertFilesMalformed:   "Choose a file in PEM form that holds the certificate, or a key without a password.",
	httpserver.CertFilesMismatch:    "Choose the key that belongs to this certificate. For certbot these are fullchain.pem and privkey.pem.",
	httpserver.CertFilesExpired:     "Let the program that renews the certificate run, and save again.",
	httpserver.CertFilesNotYetValid: "Look whether the clock of the machine is right.",
	httpserver.CertFilesNoHostName:  "Choose a certificate that names the app's address.",
}

// CertificateCode is the code a save answers with for r, such as "certificate_mismatch". A
// reason that this version has no sentence for is told as a file that cannot be read.
func CertificateCode(r httpserver.CertFilesReason) errcode.Code {
	if _, says := certificateSays[r]; !says {
		r = httpserver.CertFilesUnreadable
	}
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

// Specs are the codes of the section for the catalog of the app's table. Each stands at a
// field of a refused save or warns, and none is an answer of its own.
func Specs() map[errcode.Code]httpwire.Spec {
	says := map[errcode.Code]string{
		CodeShutsPage:         "With this list your app would refuse the page you are on now. Keep the proxy that you came through in the list and let it send X-Forwarded-Proto, or open the app by its IP address, from a device that is no proxy, and change it there.",
		CodeCertificateByName: "Open the app by its IP address, and change the certificate there. A browser that knows this name does not accept the app's own.",
		CodeAddressesUnread:   "The app cannot read the addresses of its machine at the moment. Try again.",
		CodeGateway:           "This is an address of the machine itself or of its gateway. Trust it only when the proxy runs on the machine and not in a container. Whoever reaches the app through it can claim any address, and whoever opens the app from it without the proxy is refused.",
		CodeNetwork:           "This is a whole network. Every device in it can claim any address. Enter the address of the proxy alone if it keeps one.",
	}
	maps.Copy(says, certificateCodes())
	out := make(map[errcode.Code]httpwire.Spec, len(says))
	for code, say := range says {
		out[code] = httpwire.Spec{Finding: true, Remediation: say}
	}
	return out
}
