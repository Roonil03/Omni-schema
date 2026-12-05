package lexer

import "testing"

func FuzzSchemaParsers(f *testing.F) {
	f.Add("protobuf", `syntax = "proto3"; message R { int64 id = 1; }`)
	f.Add("graphql", `type R { id: ID!, values: [String!] }`)
	f.Add("capnproto", `struct R { id @0 :Int64; }`)
	f.Fuzz(func(t *testing.T, format, input string) {
		if len(input) > 64<<10 {
			t.Skip()
		}
		switch format {
		case "protobuf":
			_, _ = (&ProtoLexer{}).Parse(input)
		case "graphql":
			_, _ = (&GraphQLLexer{}).Parse(input)
		case "capnproto":
			_, _ = (&CapnProtoLexer{}).Parse(input)
		}
	})
}
