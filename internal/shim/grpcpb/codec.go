package grpcpb

import (
	"errors"
	"fmt"

	"google.golang.org/grpc/encoding"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const CodecName = "xuishim-proto"

func init() {
	encoding.RegisterCodec(protoCodec{})
}

type protoMessage interface {
	MarshalWire() ([]byte, error)
	UnmarshalWire([]byte) error
}

// protoCodec encodes our wire structs directly with protowire while passing
// standard protobuf messages (and pass-through raw messages) untouched.
type protoCodec struct{}

func (protoCodec) Name() string { return CodecName }

func (protoCodec) Marshal(v any) ([]byte, error) {
	if m, ok := v.(protoMessage); ok {
		return m.MarshalWire()
	}
	if raw, ok := v.(*RawMessage); ok {
		return raw.Data, nil
	}
	if pm, ok := v.(proto.Message); ok {
		return proto.Marshal(pm)
	}
	return nil, fmt.Errorf("grpcpb: unsupported marshal type %T", v)
}

func (protoCodec) Unmarshal(data []byte, v any) error {
	if m, ok := v.(protoMessage); ok {
		return m.UnmarshalWire(data)
	}
	if raw, ok := v.(*RawMessage); ok {
		raw.Data = append([]byte(nil), data...)
		return nil
	}
	if pm, ok := v.(proto.Message); ok {
		return proto.Unmarshal(data, pm)
	}
	return fmt.Errorf("grpcpb: unsupported unmarshal type %T", v)
}

// RawMessage carries opaque protobuf wire bytes unchanged for pass-through RPCs.
type RawMessage struct {
	Data []byte
}

func (r *RawMessage) ProtoMessage()  {}
func (r *RawMessage) Reset()         { r.Data = nil }
func (r *RawMessage) String() string { return fmt.Sprintf("RawMessage(%d bytes)", len(r.Data)) }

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

func appendMessageField(dst []byte, num protowire.Number, m protoMessage) ([]byte, error) {
	if m == nil {
		return dst, nil
	}
	b, err := m.MarshalWire()
	if err != nil || len(b) == 0 {
		return dst, err
	}
	dst = protowire.AppendTag(dst, num, protowire.BytesType)
	return protowire.AppendBytes(dst, b), nil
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
		var err error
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
		var err error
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
		var err error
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

// Keep helper imported cleanly.
