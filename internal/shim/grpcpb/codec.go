package grpcpb

import (
	"errors"
	"fmt"

	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const CodecName = "proto"

// RawBytes carries raw protobuf wire bytes directly through grpc-go without
// requiring generated message descriptors.
type RawBytes struct {
	Data []byte
}

func (r *RawBytes) ProtoMessage()  {}
func (r *RawBytes) Reset()         { r.Data = nil }
func (r *RawBytes) String() string { return fmt.Sprintf("RawBytes(%d bytes)", len(r.Data)) }

// rawProtoCodecV2 overrides grpc-go's default "proto" codec so both RawBytes
// and standard proto.Message values marshal/unmarshal cleanly over real gRPC
// "application/grpc" (content-subtype "proto") connections with 3x-ui and Xray.
type rawProtoCodecV2 struct{}

func (rawProtoCodecV2) Name() string { return CodecName }

type protoMessage interface {
	MarshalWire() ([]byte, error)
	UnmarshalWire([]byte) error
}

func (rawProtoCodecV2) Marshal(v any) ([]byte, error) {
	switch m := v.(type) {
	case protoMessage:
		return m.MarshalWire()
	case *RawBytes:
		if m == nil {
			return nil, nil
		}
		return m.Data, nil
	case proto.Message:
		return proto.Marshal(m)
	default:
		return nil, fmt.Errorf("grpcpb: unsupported marshal type %T", v)
	}
}

func (rawProtoCodecV2) Unmarshal(data []byte, v any) error {
	switch m := v.(type) {
	case protoMessage:
		return m.UnmarshalWire(data)
	case *RawBytes:
		m.Data = append([]byte(nil), data...)
		return nil
	case proto.Message:
		return proto.Unmarshal(data, m)
	default:
		return fmt.Errorf("grpcpb: unsupported unmarshal type %T", v)
	}
}

// codecV2Adapter wraps rawProtoCodecV2 for encoding.CodecV2 and encoding.Codec.
type codecV2Adapter struct{ rawProtoCodecV2 }

func (codecV2Adapter) Marshal(v any) (mem.BufferSlice, error) {
	b, err := rawProtoCodecV2{}.Marshal(v)
	if err != nil || len(b) == 0 {
		return nil, err
	}
	return mem.BufferSlice{mem.SliceBuffer(b)}, nil
}

func (codecV2Adapter) Unmarshal(data mem.BufferSlice, v any) error {
	buf := data.MaterializeToBuffer(mem.DefaultBufferPool())
	defer buf.Free()
	return rawProtoCodecV2{}.Unmarshal(buf.ReadOnlyData(), v)
}

// codecV1Adapter exposes rawProtoCodecV2 through encoding.Codec for ForceServerCodec.
type codecV1Adapter struct{ rawProtoCodecV2 }

func init() {
	encoding.RegisterCodecV2(codecV2Adapter{})
	encoding.RegisterCodec(codecV1Adapter{})
}

// ServerCodec returns the v1 Codec adapter for grpc.ForceServerCodec.
func ServerCodec() encoding.Codec {
	return codecV1Adapter{}
}

func appendStringField(dst []byte, num protowire.Number, s string) []byte {
	if s == "" {
		return dst
	}
	dst = protowire.AppendTag(dst, num, protowire.BytesType)
	return protowire.AppendString(dst, s)
}

func appendBytesField(dst []byte, num protowire.Number, b []byte) []byte {
	if len(b) == 0 {
		return dst
	}
	dst = protowire.AppendTag(dst, num, protowire.BytesType)
	return protowire.AppendBytes(dst, b)
}

func appendBoolField(dst []byte, num protowire.Number, v bool) []byte {
	if !v {
		return dst
	}
	dst = protowire.AppendTag(dst, num, protowire.VarintType)
	return protowire.AppendVarint(dst, 1)
}

func appendInt64Field(dst []byte, num protowire.Number, v int64) []byte {
	if v == 0 {
		return dst
	}
	dst = protowire.AppendTag(dst, num, protowire.VarintType)
	return protowire.AppendVarint(dst, uint64(v))
}

func skipUnknownField(data []byte, num protowire.Number, typ protowire.Type) ([]byte, error) {
	switch typ {
	case protowire.VarintType:
		_, n := protowire.ConsumeVarint(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		return data[n:], nil
	case protowire.Fixed64Type:
		if len(data) < 8 {
			return nil, errors.New("truncated fixed64")
		}
		return data[8:], nil
	case protowire.Fixed32Type:
		if len(data) < 4 {
			return nil, errors.New("truncated fixed32")
		}
		return data[4:], nil
	case protowire.BytesType:
		_, n := protowire.ConsumeBytes(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		return data[n:], nil
	case protowire.StartGroupType:
		_, n := protowire.ConsumeGroup(num, data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		return data[n:], nil
	default:
		return nil, fmt.Errorf("unsupported wire type %d", typ)
	}
}

// EncodeAnyRaw builds a google.protobuf.Any with the exact type_url and wire payload.
func EncodeAnyRaw(typeURL string, payload []byte) (*anypb.Any, error) {
	dst := appendStringField(nil, 1, typeURL)
	dst = appendBytesField(dst, 2, payload)
	var out anypb.Any
	if err := proto.Unmarshal(dst, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddUserOperation matches xray.app.proxyman.command.AddUserOperation (field 1: User).
type AddUserOperation struct {
	UserEmail string
	UserRaw   []byte
}

func (op *AddUserOperation) MarshalWire() ([]byte, error) {
	if len(op.UserRaw) > 0 {
		return appendBytesField(nil, 1, op.UserRaw), nil
	}
	if op.UserEmail == "" {
		return nil, nil
	}
	userWire := AppendUserEmailWire(nil, op.UserEmail)
	return appendBytesField(nil, 1, userWire), nil
}

func (op *AddUserOperation) UnmarshalWire(data []byte) error {
	*op = AddUserOperation{}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			b, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			op.UserRaw = append([]byte(nil), b...)
			if email, ok := DecodeUserEmail(b); ok {
				op.UserEmail = email
			}
			data = data[m:]
			continue
		}
		var err error
		data, err = skipUnknownField(data, num, typ)
		if err != nil {
			return err
		}
	}
	return nil
}

// RemoveUserOperation matches xray.app.proxyman.command.RemoveUserOperation (field 1: email).
type RemoveUserOperation struct {
	Email string
}

func (op *RemoveUserOperation) MarshalWire() ([]byte, error) {
	return appendStringField(nil, 1, op.Email), nil
}

func (op *RemoveUserOperation) UnmarshalWire(data []byte) error {
	*op = RemoveUserOperation{}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			v, m := protowire.ConsumeString(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			op.Email = v
			data = data[m:]
			continue
		}
		var err error
		data, err = skipUnknownField(data, num, typ)
		if err != nil {
			return err
		}
	}
	return nil
}

// AppendUserEmailWire encodes an xray.core.common.protocol.User with the given email.
func AppendUserEmailWire(dst []byte, email string) []byte {
	return appendStringField(dst, 2, email)
}

// AppendVarintFieldWire appends a varint field for building test wire payloads.
func AppendVarintFieldWire(dst []byte, num protowire.Number, v uint64) []byte {
	return appendInt64Field(dst, num, int64(v))
}

// AppendBytesFieldWire appends a raw length-delimited field for building test wire payloads.
func AppendBytesFieldWire(dst []byte, num protowire.Number, payload []byte) []byte {
	return appendBytesField(dst, num, payload)
}

// EncodeAddUserAny constructs an AddUserOperation Any carrying a User with the given email.
func EncodeAddUserAny(email string, level uint32) (*anypb.Any, error) {
	var userWire []byte
	userWire = appendInt64Field(userWire, 1, int64(level))
	userWire = appendStringField(userWire, 2, email)
	opWire := appendBytesField(nil, 1, userWire)
	return EncodeAnyRaw("xray.app.proxyman.command.AddUserOperation", opWire)
}

// EncodeRemoveUserAny constructs a RemoveUserOperation Any carrying the given email.
func EncodeRemoveUserAny(email string) (*anypb.Any, error) {
	opWire := appendStringField(nil, 1, email)
	return EncodeAnyRaw("xray.app.proxyman.command.RemoveUserOperation", opWire)
}

// DecodedUser carries the fields of xray.core.common.protocol.User needed for
// live in-place relabeling via AddUserOperation without losing credentials.
type DecodedUser struct {
	Level        uint32
	Email        string
	AccountType  string
	AccountValue []byte
}

// DecodeInboundUsers parses repeated xray.core.common.protocol.User entries
// from a serialized GetInboundUserResponse payload.
func DecodeInboundUsers(data []byte) ([]DecodedUser, error) {
	var users []DecodedUser
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			b, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			u, err := decodeUserWire(b)
			if err != nil {
				return nil, err
			}
			users = append(users, u)
			data = data[m:]
			continue
		}
		var err error
		data, err = skipUnknownField(data, num, typ)
		if err != nil {
			return nil, err
		}
	}
	return users, nil
}

func decodeUserWire(data []byte) (DecodedUser, error) {
	var u DecodedUser
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return DecodedUser{}, protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return DecodedUser{}, protowire.ParseError(m)
			}
			u.Level = uint32(v)
			data = data[m:]
		case num == 2 && typ == protowire.BytesType:
			s, m := protowire.ConsumeString(data)
			if m < 0 {
				return DecodedUser{}, protowire.ParseError(m)
			}
			u.Email = s
			data = data[m:]
		case num == 3 && typ == protowire.BytesType:
			tmBytes, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return DecodedUser{}, protowire.ParseError(m)
			}
			data = data[m:]
			for len(tmBytes) > 0 {
				tn, tt, tnRead := protowire.ConsumeTag(tmBytes)
				if tnRead < 0 {
					return DecodedUser{}, protowire.ParseError(tnRead)
				}
				tmBytes = tmBytes[tnRead:]
				if tn == 1 && tt == protowire.BytesType {
					s, sm := protowire.ConsumeString(tmBytes)
					if sm < 0 {
						return DecodedUser{}, protowire.ParseError(sm)
					}
					u.AccountType = s
					tmBytes = tmBytes[sm:]
				} else if tn == 2 && tt == protowire.BytesType {
					vb, vm := protowire.ConsumeBytes(tmBytes)
					if vm < 0 {
						return DecodedUser{}, protowire.ParseError(vm)
					}
					u.AccountValue = append([]byte(nil), vb...)
					tmBytes = tmBytes[vm:]
				} else {
					var err error
					tmBytes, err = skipUnknownField(tmBytes, tn, tt)
					if err != nil {
						return DecodedUser{}, err
					}
				}
			}
		default:
			var err error
			data, err = skipUnknownField(data, num, typ)
			if err != nil {
				return DecodedUser{}, err
			}
		}
	}
	return u, nil
}

// EncodeAddUserWithAccountAny constructs an AddUserOperation Any carrying a full
// User message including its TypedMessage Account credentials.
func EncodeAddUserWithAccountAny(email string, level uint32, accountType string, accountValue []byte) (*anypb.Any, error) {
	var userWire []byte
	userWire = appendInt64Field(userWire, 1, int64(level))
	userWire = appendStringField(userWire, 2, email)
	if accountType != "" || len(accountValue) > 0 {
		var tmWire []byte
		tmWire = appendStringField(tmWire, 1, accountType)
		tmWire = appendBytesField(tmWire, 2, accountValue)
		userWire = appendBytesField(userWire, 3, tmWire)
	}
	opWire := appendBytesField(nil, 1, userWire)
	return EncodeAnyRaw("xray.app.proxyman.command.AddUserOperation", opWire)
}

// DecodeListInboundTags extracts inbound tags from a serialized
// ListInboundsResponse (field 1: repeated InboundHandlerConfig -> field 1: tag).
func DecodeListInboundTags(data []byte) []string {
	var tags []string
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return tags
		}
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			b, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return tags
			}
			if tag := extractTagFromHandlerConfig(b); tag != "" {
				tags = append(tags, tag)
			}
			data = data[m:]
			continue
		}
		var err error
		data, err = skipUnknownField(data, num, typ)
		if err != nil {
			return tags
		}
	}
	return tags
}

// EncodeListInboundsTagsOnlyAny builds a ListInboundsRequest with isOnlyTags=true.
func EncodeListInboundsTagsOnlyAny() *RawBytes {
	var dst []byte
	dst = appendBoolField(dst, 1, true)
	return &RawBytes{Data: dst}
}

// DecodeInboundUserEmails extracts all User.email values from a GetInboundUserResponse payload.
func DecodeInboundUserEmails(data []byte) []string {
	var emails []string
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return emails
		}
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			b, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return emails
			}
			if email, ok := DecodeUserEmail(b); ok {
				emails = append(emails, email)
			}
			data = data[m:]
			continue
		}
		var err error
		data, err = skipUnknownField(data, num, typ)
		if err != nil {
			return emails
		}
	}
	return emails
}

// DecodeUserEmail extracts field 2 (email) from a serialized xray.core.common.protocol.User.
func DecodeUserEmail(data []byte) (email string, ok bool) {
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return "", false
		}
		data = data[n:]
		if num == 2 && typ == protowire.BytesType {
			s, m := protowire.ConsumeString(data)
			if m < 0 {
				return "", false
			}
			return s, true
		}
		var err error
		data, err = skipUnknownField(data, num, typ)
		if err != nil {
			return "", false
		}
	}
	return "", false
}

// RewriteUserEmail replaces field 2 (email) in a serialized xray.core.common.protocol.User
// while keeping every other field (account TypedMessage, level, etc.) byte-identical.
func RewriteUserEmail(data []byte, newEmail string) ([]byte, bool, error) {
	var out []byte
	var replaced bool
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, false, protowire.ParseError(n)
		}
		rawTag := data[:n]
		data = data[n:]
		if num == 2 && typ == protowire.BytesType {
			_, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, false, protowire.ParseError(m)
			}
			data = data[m:]
			out = append(out, rawTag...)
			out = protowire.AppendString(out, newEmail)
			replaced = true
			continue
		}
		switch typ {
		case protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return nil, false, protowire.ParseError(m)
			}
			out = append(out, rawTag...)
			out = protowire.AppendVarint(out, v)
			data = data[m:]
		case protowire.Fixed64Type:
			if len(data) < 8 {
				return nil, false, errors.New("truncated fixed64")
			}
			out = append(out, rawTag...)
			out = append(out, data[:8]...)
			data = data[8:]
		case protowire.Fixed32Type:
			if len(data) < 4 {
				return nil, false, errors.New("truncated fixed32")
			}
			out = append(out, rawTag...)
			out = append(out, data[:4]...)
			data = data[4:]
		case protowire.BytesType:
			b, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, false, protowire.ParseError(m)
			}
			out = append(out, rawTag...)
			out = protowire.AppendBytes(out, b)
			data = data[m:]
		default:
			return nil, false, fmt.Errorf("unsupported wire type %d in User", typ)
		}
	}
	return out, replaced, nil
}

// RewriteAddUserOpEmail rewrites User.email inside a serialized AddUserOperation
// (field 1: User message) while preserving all credentials untouched.
func RewriteAddUserOpEmail(data []byte, rewrite func(string) string) ([]byte, bool, error) {
	var out []byte
	var changed bool
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, false, protowire.ParseError(n)
		}
		rawTag := data[:n]
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			userBytes, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, false, protowire.ParseError(m)
			}
			data = data[m:]
			email, ok := DecodeUserEmail(userBytes)
			if ok && email != "" {
				rewritten := rewrite(email)
				if rewritten != email {
					updatedUser, _, err := RewriteUserEmail(userBytes, rewritten)
					if err != nil {
						return nil, false, err
					}
					out = append(out, rawTag...)
					out = protowire.AppendBytes(out, updatedUser)
					changed = true
					continue
				}
			}
			out = append(out, rawTag...)
			out = protowire.AppendBytes(out, userBytes)
			continue
		}
		next, err := skipUnknownField(data, num, typ)
		if err != nil {
			return nil, false, err
		}
		out = append(out, rawTag...)
		out = append(out, data[:len(data)-len(next)]...)
		data = next
	}
	return out, changed, nil
}

// RewriteRemoveUserOpEmail rewrites field 1 (email) inside a serialized RemoveUserOperation.
func RewriteRemoveUserOpEmail(data []byte, rewrite func(string) string) ([]byte, bool, error) {
	var out []byte
	var changed bool
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, false, protowire.ParseError(n)
		}
		rawTag := data[:n]
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			email, m := protowire.ConsumeString(data)
			if m < 0 {
				return nil, false, protowire.ParseError(m)
			}
			data = data[m:]
			rewritten := rewrite(email)
			if rewritten != email {
				out = append(out, rawTag...)
				out = protowire.AppendString(out, rewritten)
				changed = true
				continue
			}
			out = append(out, rawTag...)
			out = protowire.AppendString(out, email)
			continue
		}
		next, err := skipUnknownField(data, num, typ)
		if err != nil {
			return nil, false, err
		}
		out = append(out, rawTag...)
		out = append(out, data[:len(data)-len(next)]...)
		data = next
	}
	return out, changed, nil
}

// RewriteGetInboundUserResp strips shim prefixes from repeated User.email (field 1).
func RewriteGetInboundUserResp(data []byte, unrewrite func(string) string) ([]byte, error) {
	var out []byte
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		rawTag := data[:n]
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			userBytes, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			data = data[m:]
			if email, ok := DecodeUserEmail(userBytes); ok && email != "" {
				orig := unrewrite(email)
				if orig != email {
					updated, _, err := RewriteUserEmail(userBytes, orig)
					if err != nil {
						return nil, err
					}
					out = append(out, rawTag...)
					out = protowire.AppendBytes(out, updated)
					continue
				}
			}
			out = append(out, rawTag...)
			out = protowire.AppendBytes(out, userBytes)
			continue
		}
		next, err := skipUnknownField(data, num, typ)
		if err != nil {
			return nil, err
		}
		out = append(out, rawTag...)
		out = append(out, data[:len(data)-len(next)]...)
		data = next
	}
	return out, nil
}

// EncodeVarintField is exported for building test wire payloads.
func EncodeVarintField(dst []byte, num protowire.Number, v uint64) []byte {
	dst = protowire.AppendTag(dst, num, protowire.VarintType)
	return protowire.AppendVarint(dst, v)
}
