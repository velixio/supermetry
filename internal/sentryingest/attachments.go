package sentryingest

import (
	"supermetry/internal/appattach"
	"supermetry/internal/appingest"
)

// symbolicationAttachmentBytes caps the attachment content an event may carry
// through the symbolication queue, which is bounded by event count, not size.
const symbolicationAttachmentBytes = 128 << 10

// preparedAttachments is what Prepare decided for one envelope's attachments.
type preparedAttachments struct {
	appattach.Result
	overCount, withoutEvent, refused int
}

// prepareAttachments scrubs, classifies and caps the attachment items of an
// envelope. Declared minidumps are processed separately, even beyond
// the attachment count limit. Files identified only by a .dmp suffix
// are refused by Prepare and never reach the minidump processor.
func (h *Handler) prepareAttachments(items []Item) preparedAttachments {
	var in []appattach.Input
	var p preparedAttachments
	hasEvent := false
	ordinary, declaredDumps, oversize := 0, 0, 0
	for _, it := range items {
		switch it.Type {
		case "event":
			hasEvent = true
		case "attachment":
			in = append(in, appattach.Input{Name: it.Filename, ContentType: it.ContentType, AttachmentType: it.AttachmentType, Payload: it.Payload})
			if it.AttachmentType == "event.minidump" {
				if len(in) <= appattach.MaxPerEvent {
					declaredDumps++
				}
				continue
			}
			ordinary++
			if len(in) > appattach.MaxPerEvent {
				p.overCount++
			} else if len(it.Payload) > MaxAttachment {
				oversize++
			}
		}
	}
	if !hasEvent || len(in) == 0 {
		return preparedAttachments{withoutEvent: ordinary}
	}
	res := appattach.Prepare(in, ScrubText)
	for i, f := range res.Files {
		if appattach.Inline(f.ContentType) { // still part of the request body
			res.Files[i].Data = append(make([]byte, 0, len(f.Data)), f.Data...)
		}
	}
	if n := res.TooLarge - oversize; n > 0 {
		h.stats.Add("attachment_too_large", uint64(n))
	}
	if res.Minidump > 0 {
		h.stats.Add("attachment_minidump_skipped", uint64(res.Minidump))
	}
	if res.Unsupported > 0 {
		h.stats.Add("attachment_unsupported", uint64(res.Unsupported))
	}
	p.refused = res.Unsupported + res.Minidump - declaredDumps
	p.Result = res
	return p
}

// symbolicationAttachments returns the attachments to carry with an event that waits
// for symbolication: all of them when small, else metadata only.
func (h *Handler) symbolicationAttachments(p preparedAttachments) ([]appingest.AttachmentMeta, []appattach.File) {
	total := 0
	for _, f := range p.Files {
		total += len(f.Data)
	}
	if total <= symbolicationAttachmentBytes {
		return p.Metas, p.Files
	}
	h.stats.Add("attachment_symbolication_cap", uint64(len(p.Files)))
	metas := make([]appingest.AttachmentMeta, len(p.Metas))
	copy(metas, p.Metas)
	for i := range metas {
		metas[i].Stored = false
	}
	return metas, nil
}
