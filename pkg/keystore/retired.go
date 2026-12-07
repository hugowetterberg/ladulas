package keystore

import (
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// retiredFields are store document fields a feature that no longer exists
// left behind. They are reserved in store.proto, so a store written before
// they were retired parses — protobuf keeps what it does not recognise as
// unknown fields — but it would also write them back, on every save, forever.
//
// 8 and 14 were project publishing (architecture §6): the projects this
// instance published to its approvers, and whether it published one
// automatically when a signature was asked for in it.
var retiredFields = map[protowire.Number]bool{
	8:  true,
	14: true,
}

// dropRetired removes the retired fields from a freshly parsed document, so
// that the next write leaves them behind.
//
// Only those. Every other unknown field is kept, because one written by a newer
// build is something this build has no business throwing away: an instance
// that is downgraded and then upgraded again should not have lost anything on
// the way.
func dropRetired(doc *storepb.StoreDocument) {
	unknown := doc.ProtoReflect().GetUnknown()
	if len(unknown) == 0 {
		return
	}

	kept := make([]byte, 0, len(unknown))

	for len(unknown) > 0 {
		number, _, n := protowire.ConsumeField(unknown)
		if n < 0 {
			// Unknown bytes that do not parse are not this function's to
			// judge. Leave the whole of it as it was.
			return
		}

		if !retiredFields[number] {
			kept = append(kept, unknown[:n]...)
		}

		unknown = unknown[n:]
	}

	doc.ProtoReflect().SetUnknown(kept)
}
