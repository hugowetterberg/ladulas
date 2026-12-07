package keystore

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// TestAStoreThatPublishedProjectsOpensAndForgetsThem: a store written while
// project publishing existed carries its publications and the auto-publish
// setting in fields 8 and 14. It must still open, and the next write must
// leave them behind — while a field this build has never heard of, written by
// a newer one, survives.
func TestAStoreThatPublishedProjectsOpensAndForgetsThem(t *testing.T) {
	body, err := proto.Marshal(&storepb.StoreDocument{
		Version:      storeFormat,
		InstanceName: "workstation",
	})
	if err != nil {
		t.Fatal(err)
	}

	// A publication, as the old message would have put it.
	body = protowire.AppendTag(body, 8, protowire.BytesType)
	body = protowire.AppendBytes(body, []byte{0x0a, 0x04, 'd', 'o', 'c', 's'})
	// auto_publish = false, as an instance that had turned it off left it.
	body = protowire.AppendTag(body, 14, protowire.VarintType)
	body = protowire.AppendVarint(body, 0)
	// Something from the future.
	future := protowire.AppendTag(nil, 99, protowire.VarintType)
	future = protowire.AppendVarint(future, 7)
	body = append(body, future...)

	var doc storepb.StoreDocument

	if err := proto.Unmarshal(body, &doc); err != nil {
		t.Fatalf("an old store does not parse: %v", err)
	}

	dropRetired(&doc)

	if doc.GetInstanceName() != "workstation" {
		t.Errorf("the instance name is %q", doc.GetInstanceName())
	}

	if got := doc.ProtoReflect().GetUnknown(); !bytes.Equal(got, future) {
		t.Errorf("the unknown fields left are %x, want %x", []byte(got), future)
	}

	written, err := proto.Marshal(&doc)
	if err != nil {
		t.Fatal(err)
	}

	for rest := written; len(rest) > 0; {
		number, _, n := protowire.ConsumeField(rest)
		if n < 0 {
			t.Fatalf("the rewritten document does not parse: %d", n)
		}

		if retiredFields[number] {
			t.Errorf("field %d was written back", number)
		}

		rest = rest[n:]
	}
}
