package agent

import "strings"

// Category names of bounce groups (same literals as app/modules/constants.go;
// this package must not import app/modules).
const (
	CategoryIPBlocked       = "ip_blocked"
	CategoryRateLimited     = "rate_limited"
	CategorySenderBlocked   = "sender_blocked"
	CategoryAuthFailure     = "auth_failure"
	CategoryContentRejected = "content_rejected"
	CategoryMessageTooLarge = "message_too_large"
	CategoryServerConfig    = "server_config"
	CategoryUnknownFailure  = "unknown_failure"
	CategoryUserUnknown     = "user_unknown"
	CategoryMailboxFull     = "mailbox_full"
	CategoryMailboxDisabled = "mailbox_disabled"
	// The recipient side refuses by its own receive limits or delivery settings.
	CategoryRecipientRestricted = "recipient_restricted"
	CategoryDomainNotFound      = "domain_not_found"
	CategoryDeliveryDelay       = "delivery_delay"
	// DNS lookup failures whose name MailCare looked up again and found to
	// exist: the resolver of the sending side's mail server, or the receiving side's / a third party's DNS.
	CategoryDNSResolverFailure = "dns_resolver_failure"
	CategoryDNSFailureExternal = "dns_failure_external"
	// A temporary DNS lookup failure whose name MailCare has not verified yet.
	CategoryDNSLookupFailure = "dns_lookup_failure"
	// DMARC categories: records of DMARC aggregate reports that failed DMARC.
	CategoryDMARCSPFMissing       = "dmarc_spf_missing"
	CategoryDMARCDKIMFailed       = "dmarc_dkim_failed"
	CategoryDMARCNotAuthenticated = "dmarc_not_authenticated"
)

// IsDMARCCategory reports whether a group bundles records of DMARC aggregate
// reports instead of bounce notices.
func IsDMARCCategory(category string) bool {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case CategoryDMARCSPFMissing, CategoryDMARCDKIMFailed, CategoryDMARCNotAuthenticated:
		return true
	}
	return false
}

// CategoryInfo is the English glossary entry of one group category as the
// prompt explains it to the agent.
type CategoryInfo struct {
	// Description is a one-line explanation of what the category means.
	Description string
	// Unit says what groups.unit_value is for this category (the thing the
	// mail administrator acts on, or the recipient-side thing at fault).
	Unit string
	// Authority says what groups.authority is for this category (the party
	// that decides the outcome); "" when the category has no authority.
	Authority string
	// Guidance is the focus of the recommended actions for this category,
	// written from the mail administrator's point of view.
	Guidance string
	// Actionable is true when the mail administrator can fix the problem.
	Actionable bool
}

// CategoryGlossary maps a category name to its glossary entry. The prompt
// uses it to lead the group summary with the category and to steer the
// requested actions; the Web UI has separate translations.
var CategoryGlossary = map[string]CategoryInfo{
	CategoryIPBlocked: {
		Description: "The sending IP is listed on a DNS blacklist or blocked by the recipient's MTA because of its reputation.",
		Unit:        "the sending IP address that is blocked",
		Authority:   "the blacklist provider that lists the IP, or the recipient domain when no list is named",
		Guidance:    "give the delisting steps for the named blacklist (its lookup and removal request page, what to check before requesting removal), how to find and stop the traffic that caused the listing, and how to verify the IP is clean again",
		Actionable:  true,
	},
	CategoryRateLimited: {
		Description: "The recipient domain is throttling or temporarily deferring mail from the sending IP or server (too many messages or connections).",
		Unit:        "the sending IP or server that is being throttled",
		Authority:   "the recipient domain that applies the limit",
		Guidance:    "give the sending rate, connection and queue settings to adjust on the sending MTA for that domain, and how to confirm the deferrals stop",
		Actionable:  true,
	},
	CategoryAuthFailure: {
		Description: "The recipient domain rejects the mail because sender authentication fails (SPF, DKIM, DMARC, reverse DNS / PTR or HELO checks).",
		Unit:        "the sending domain whose authentication records are checked",
		Authority:   "the recipient domain that enforces the check",
		Guidance:    "give the SPF, DKIM, DMARC, PTR or HELO fixes to make on the sending domain and MTA, exactly which record or setting to change, and how to verify the fix",
		Actionable:  true,
	},
	CategorySenderBlocked: {
		Description: "The recipient domain rejects mail from the sender address (the address itself is blocked, denied or has a poor reputation).",
		Unit:        "the sender address that is rejected",
		Authority:   "the recipient domain that blocks the address",
		Guidance:    "give the steps to restore the reputation of that sender address (stop the offending traffic, request unblocking from the recipient domain, consider a different sender address) and how to verify the block is lifted",
		Actionable:  true,
	},
	CategoryContentRejected: {
		Description: "The recipient domain rejects the message because of its content (spam score, virus or malware detection, attachment type or policy).",
		Unit:        "the sender address whose messages are rejected",
		Authority:   "the recipient domain that applies the content policy",
		Guidance:    "identify what in the message content or attachments triggers the rejection and give the changes to make to the sent mail (content, attachments, links, sending practice) and how to verify",
		Actionable:  true,
	},
	CategoryMessageTooLarge: {
		Description: "The recipient domain rejects the message because it exceeds its size limit.",
		Unit:        "the sender address that sends the oversized messages",
		Authority:   "the recipient domain that enforces the size limit",
		Guidance:    "give the size limit to respect for that domain and how to reduce or split the messages (attachments, links to files) sent by that sender address",
		Actionable:  true,
	},
	CategoryServerConfig: {
		Description: "The sending MTA cannot deliver because of its configuration (relay denied, TLS or STARTTLS problems, HELO rejected, protocol or command errors).",
		Unit:        "the sending MTA (the reporting MTA) whose configuration is at fault",
		Authority:   "the recipient domain that rejects the session",
		Guidance:    "give the MTA configuration changes to make on the sending server (relay, TLS certificates and protocols, HELO name, DNS) and how to verify delivery works again",
		Actionable:  true,
	},
	CategoryUnknownFailure: {
		Description: "A permanent failure that matches no known pattern; the cause has to be read from the diagnostic text itself.",
		Unit:        "the recipient domain that reported the failure",
		Authority:   "the status code and diagnostic template of the failure",
		Guidance:    "determine the actual cause from the notices, say which of the known categories it resembles if any, and give the concrete actions the sending-side mail administrator can take",
		Actionable:  true,
	},
	CategoryDNSResolverFailure: {
		Description: "A notice reports a failed DNS lookup (e.g. \"Host not found, try again\") for a name that MailCare looked up again and found to exist, and the notice came from the sending side's mail server: that server's name resolution is failing.",
		Unit:        "the sending-side mail server (the reporting MTA) whose DNS resolution failed",
		Guidance:    "the name was verified to exist, so give the checks of that mail server's name resolution: its resolver configuration (resolv.conf), the local caching resolver (e.g. unbound or systemd-resolved) and the upstream resolver it forwards to, reachability of UDP and TCP port 53, DNSSEC validation failures, and EDNS / large responses being dropped; say that a one-off failure for a single domain is weak evidence of a resolver problem while many domains failing at the same time is strong evidence, and how to verify name resolution works again",
		Actionable:  true,
	},
	CategoryDNSLookupFailure: {
		Description: "A notice reports a temporary DNS lookup failure (e.g. \"Host not found, try again\") for a name that MailCare has not verified yet (the DNS check is off, or no resolver could be asked): the fault may lie with the resolver of the sending side's mail server or with the receiving side's DNS. MailCare verifies the name again at the next grouping.",
		Unit:        "the recipient domain whose lookup failed",
		Guidance:    "say which side the notices point to, if any; give the lookups that tell the two apart (the name through the resolver of the sending side's mail server, through an independent public resolver and at the domain's authoritative name servers) and the checks of the sending side's resolver path if the failure repeats for many domains",
		Actionable:  true,
	},
	CategoryUserUnknown: {
		Description: "The recipient address does not exist (user unknown, no such user, recipient not found).",
		Unit:        "the recipient address that does not exist",
		Guidance:    "tell the recipient address owner to remove or correct the address; nothing on the sending side's mail server needs to change",
		Actionable:  false,
	},
	CategoryMailboxFull: {
		Description: "The recipient mailbox is over quota or out of storage.",
		Unit:        "the recipient address whose mailbox is full",
		Guidance:    "tell the recipient (or the recipient address owner) that the mailbox must be emptied; nothing on the sending side's mail server needs to change",
		Actionable:  false,
	},
	CategoryMailboxDisabled: {
		Description: "The recipient mailbox is disabled, inactive or suspended.",
		Unit:        "the recipient address whose mailbox is disabled",
		Guidance:    "tell the recipient address owner that the mailbox is disabled and the address should be removed or replaced; nothing on the sending side's mail server needs to change",
		Actionable:  false,
	},
	CategoryRecipientRestricted: {
		Description: "The recipient side refuses the mail because of a limit or setting there: the recipient mailbox receives more mail than its provider allows in a period (Gmail \"receiving mail at a rate\", Microsoft 365 5.2.122, iCloud \"excessive volume\"), a mailbox or group accepts only some senders (Exchange delivery restrictions, 5.7.124 / 5.7.129 / 5.7.133-5.7.136), or the recipient domain's mail gateway is not set up to accept for it.",
		Unit:        "the recipient address whose side refuses",
		Guidance:    "say which limit or setting of the recipient side the notices show and that the sending side's mail server is not at fault; for a receive limit, say that a later retry is delivered once the recipient receives less and that sending many messages to the same address at once should be spread out; for a delivery restriction or gateway setting, tell the recipient (or the recipient domain administrator) to allow the sender",
		Actionable:  false,
	},
	CategoryDomainNotFound: {
		Description: "The recipient domain does not exist or has no usable MX record, so the mail cannot be routed.",
		Unit:        "the recipient domain that cannot be resolved",
		Guidance:    "tell the recipient address owner that the domain is invalid (typo or expired domain) and should be corrected; nothing on the sending side's mail server needs to change",
		Actionable:  false,
	},
	CategoryDeliveryDelay: {
		Description: "Delivery to the recipient domain is delayed (connection timeouts, greylisting, temporary failures); the mail is still queued.",
		Unit:        "the recipient domain that is slow or unreachable",
		Guidance:    "say whether the delay looks temporary and what to tell the recipient domain administrator if it persists; nothing on the sending side's mail server needs to change unless the notices show otherwise",
		Actionable:  false,
	},
	CategoryDNSFailureExternal: {
		Description: "A notice reports a failed DNS lookup for the recipient domain or its mail server, and MailCare's lookup of the name puts the fault outside the sending side's mail server: the name has an address to deliver to and the notice came from a third-party server (its resolver is at fault), or the receiving side's DNS is broken (no MX target with an address, a null MX, resolvers or name servers failing or disagreeing), or a host name of the receiving side (not the recipient domain) does not exist.",
		Unit:        "the recipient domain whose DNS lookup failed",
		Guidance:    "say that the domain exists and the failure lies with the receiving side's DNS or a third party's resolver, whether it looks temporary, and what to tell the recipient domain administrator if it persists; nothing on the sending side's mail server needs to change",
		Actionable:  false,
	},
	CategoryDMARCSPFMissing: {
		Description: "Receivers report mail with the domain in From that failed DMARC: an SPF domain aligned with it (same organizational domain, e.g. the HELO name of a server) publishes no usable SPF record (none, neutral, temperror, permerror) and no DKIM signature of the domain verified.",
		Unit:        "the domain in From of the failing mail (the domain whose DNS records and senders are checked)",
		Guidance:    "for each sending IP in the records, say whether it looks like a server of the domain owner (its host name, the SPF domain it used) or not; for the servers of the domain give the SPF record to publish for the aligned SPF domain (and the DKIM signing to set up) and how to verify with the next reports; for sources that do not belong to the domain owner say so",
		Actionable:  true,
	},
	CategoryDMARCDKIMFailed: {
		Description: "Receivers report mail with the domain in From that failed DMARC: the mail carried a DKIM signature of the domain that did not verify, and SPF did not pass with alignment. Typical causes are a forwarder or a security gateway on the receiving side that changed the mail, or a wrong DKIM key or setup on the sending side; the report alone does not tell which.",
		Unit:        "the domain in From of the failing mail",
		Guidance:    "for each sending IP in the records, say whether it looks like a forwarder or security gateway of the receiving side (e.g. a known mail security service) or a server of the domain owner; for forwarders say that the sending side cannot fix the breakage and what the receiving side can do (e.g. ARC); for servers of the domain give the DKIM key or signing fix and the SPF entry to add, and how to verify with the next reports",
		Actionable:  true,
	},
	CategoryDMARCNotAuthenticated: {
		Description: "Receivers report mail with the domain in From that failed DMARC: no DKIM signature of the domain, and SPF either checked another domain or does not authorize the sending IP for the domain (or an identifier passed but strict alignment failed). It is either a legitimate sender of the domain that is not set up (e.g. a service missing from the SPF record) or somebody using the domain without authorization (spoofing, phishing); the report alone does not tell which.",
		Unit:        "the domain in From of the failing mail",
		Guidance:    "for each sending IP in the records, say whether it looks like a legitimate sending service of the domain owner (its host name, the envelope domain, the volume) or an unauthorized sender; for legitimate services give the SPF entry and DKIM signing to set up; for unauthorized senders say whether the published policy (p=) already makes receivers reject or quarantine the mail and whether it should be tightened",
		Actionable:  true,
	},
}

// unknownCategory is used for groups whose category is empty or not in the
// glossary (an index written before categories existed, or a newer rule).
var unknownCategory = CategoryInfo{
	Description: "Category not classified by MailCare; determine the kind of problem from the notices.",
	Unit:        "the thing the sending-side mail administrator has to act on, as far as MailCare could tell",
	Authority:   "the party that decides the outcome, as far as MailCare could tell",
	Guidance:    "determine the kind of problem from the notices and give the concrete actions the sending-side mail administrator can take",
	Actionable:  true,
}

// categoryInfoFor returns the glossary entry of a category name (trimmed and
// lower-cased) and whether it was found.
func categoryInfoFor(name string) (CategoryInfo, bool) {
	info, ok := CategoryGlossary[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return unknownCategory, false
	}
	return info, true
}
