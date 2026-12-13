// The relay calls testdata/vectors signed with pkg/identity.

import { fromBinary } from "@bufbuild/protobuf";

import { SignedRelayCallSchema, type SignedRelayCall } from "../src/gen/ladulas/v1/wakeup_pb.js";
import vectors from "./vectors.json";

interface Vector {
  name: string;
  valid: boolean;
  signed: string;
}

export const file = vectors as { issuedAt: string; vectors: Vector[] };
export const issuedAt = Date.parse(file.issuedAt);

export function vector(name: string): SignedRelayCall {
  const v = file.vectors.find((x) => x.name === name);

  if (!v) {
    throw new Error(`no vector ${name}`);
  }

  const bytes = Uint8Array.from(atob(v.signed), (c) => c.charCodeAt(0));

  return fromBinary(SignedRelayCallSchema, bytes);
}
