package grpcpb

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const HandlerServiceName = "xray.app.proxyman.command.HandlerService"

type AlterInboundRequest struct {
	Tag       string
	Operation *anypb.Any
}

func (r *AlterInboundRequest) MarshalWire() ([]byte, error) {
	var dst []byte
	dst = appendStringField(dst, 1, r.Tag)
	if r.Operation != nil {
		b, err := proto.Marshal(r.Operation)
		if err != nil {
			return nil, err
		}
		dst = appendBytesField(dst, 2, b)
	}
	return dst, nil
}

func (r *AlterInboundRequest) UnmarshalWire(data []byte) error {
	*r = AlterInboundRequest{}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Tag = v
			data = data[m:]
		case num == 2 && typ == protowire.BytesType:
			b, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			var a anypb.Any
			if err := proto.Unmarshal(b, &a); err != nil {
				return err
			}
			r.Operation = &a
			data = data[m:]
		default:
			var err error
			data, err = skipUnknownField(data, num, typ)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

type AlterInboundResponse struct{}

func (r *AlterInboundResponse) MarshalWire() ([]byte, error) { return nil, nil }
func (r *AlterInboundResponse) UnmarshalWire([]byte) error   { return nil }

type GetInboundUserRequest struct {
	Tag   string
	Email string
}

func (r *GetInboundUserRequest) MarshalWire() ([]byte, error) {
	var dst []byte
	dst = appendStringField(dst, 1, r.Tag)
	dst = appendStringField(dst, 2, r.Email)
	return dst, nil
}

func (r *GetInboundUserRequest) UnmarshalWire(data []byte) error {
	*r = GetInboundUserRequest{}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Tag = v
			data = data[m:]
		case num == 2 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Email = v
			data = data[m:]
		default:
			var err error
			data, err = skipUnknownField(data, num, typ)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

type GetInboundUserResponse struct {
	Raw []byte
}

func (r *GetInboundUserResponse) MarshalWire() ([]byte, error) { return r.Raw, nil }
func (r *GetInboundUserResponse) UnmarshalWire(data []byte) error {
	r.Raw = append([]byte(nil), data...)
	return nil
}

type GetInboundUsersCountResponse struct {
	Count int64
}

func (r *GetInboundUsersCountResponse) MarshalWire() ([]byte, error) {
	return appendInt64Field(nil, 1, r.Count), nil
}

func (r *GetInboundUsersCountResponse) UnmarshalWire(data []byte) error {
	*r = GetInboundUsersCountResponse{}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]
		if num == 1 && typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Count = int64(v)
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

type HandlerServiceServer interface {
	AddInbound(context.Context, *RawBytes) (*RawBytes, error)
	AlterInbound(context.Context, *AlterInboundRequest) (*AlterInboundResponse, error)
	GetInboundUsers(context.Context, *GetInboundUserRequest) (*GetInboundUserResponse, error)
	GetInboundUsersCount(context.Context, *GetInboundUserRequest) (*GetInboundUsersCountResponse, error)
	Passthrough(method string, ctx context.Context, raw *RawBytes) (*RawBytes, error)
}

type HandlerServiceClient interface {
	AlterInbound(ctx context.Context, in *AlterInboundRequest, opts ...grpc.CallOption) (*AlterInboundResponse, error)
	GetInboundUsers(ctx context.Context, in *GetInboundUserRequest, opts ...grpc.CallOption) (*GetInboundUserResponse, error)
	GetInboundUsersCount(ctx context.Context, in *GetInboundUserRequest, opts ...grpc.CallOption) (*GetInboundUsersCountResponse, error)
	Passthrough(ctx context.Context, method string, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
}

type handlerClient struct{ cc grpc.ClientConnInterface }

func NewHandlerServiceClient(cc grpc.ClientConnInterface) HandlerServiceClient {
	return &handlerClient{cc: cc}
}

func (c *handlerClient) AlterInbound(ctx context.Context, in *AlterInboundRequest, opts ...grpc.CallOption) (*AlterInboundResponse, error) {
	out := new(AlterInboundResponse)
	err := c.cc.Invoke(ctx, "/xray.app.proxyman.command.HandlerService/AlterInbound", in, out, opts...)
	return out, err
}

func (c *handlerClient) GetInboundUsers(ctx context.Context, in *GetInboundUserRequest, opts ...grpc.CallOption) (*GetInboundUserResponse, error) {
	out := new(GetInboundUserResponse)
	err := c.cc.Invoke(ctx, "/xray.app.proxyman.command.HandlerService/GetInboundUsers", in, out, opts...)
	return out, err
}

func (c *handlerClient) GetInboundUsersCount(ctx context.Context, in *GetInboundUserRequest, opts ...grpc.CallOption) (*GetInboundUsersCountResponse, error) {
	out := new(GetInboundUsersCountResponse)
	err := c.cc.Invoke(ctx, "/xray.app.proxyman.command.HandlerService/GetInboundUsersCount", in, out, opts...)
	return out, err
}

func (c *handlerClient) Passthrough(ctx context.Context, method string, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.proxyman.command.HandlerService/"+method, in, out, opts...)
	return out, err
}

type UnimplementedHandlerServiceServer struct{}

func (UnimplementedHandlerServiceServer) AddInbound(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, status.Error(codes.Unimplemented, "AddInbound not implemented")
}
func (UnimplementedHandlerServiceServer) AlterInbound(context.Context, *AlterInboundRequest) (*AlterInboundResponse, error) {
	return nil, status.Error(codes.Unimplemented, "AlterInbound not implemented")
}
func (UnimplementedHandlerServiceServer) GetInboundUsers(context.Context, *GetInboundUserRequest) (*GetInboundUserResponse, error) {
	return nil, status.Error(codes.Unimplemented, "GetInboundUsers not implemented")
}
func (UnimplementedHandlerServiceServer) GetInboundUsersCount(context.Context, *GetInboundUserRequest) (*GetInboundUsersCountResponse, error) {
	return nil, status.Error(codes.Unimplemented, "GetInboundUsersCount not implemented")
}
func (UnimplementedHandlerServiceServer) Passthrough(string, context.Context, *RawBytes) (*RawBytes, error) {
	return nil, status.Error(codes.Unimplemented, "passthrough not implemented")
}

func RegisterHandlerServiceServer(s grpc.ServiceRegistrar, srv HandlerServiceServer) {
	unary := func(method string, fn func(context.Context, any) (any, error)) grpc.MethodHandler {
		return func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			req := &methodReq{method: method}
			if err := dec(req); err != nil {
				return nil, err
			}
			if interceptor == nil {
				return fn(ctx, req.msg)
			}
			info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.proxyman.command.HandlerService/" + method}
			return interceptor(ctx, req.msg, info, func(ctx context.Context, r any) (any, error) {
				return fn(ctx, r)
			})
		}
	}
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: HandlerServiceName,
		HandlerType: (*HandlerServiceServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "AddInbound", Handler: unary("AddInbound", func(ctx context.Context, r any) (any, error) { return srv.AddInbound(ctx, r.(*RawBytes)) })},
			{MethodName: "RemoveInbound", Handler: unary("RemoveInbound", func(ctx context.Context, r any) (any, error) {
				return srv.Passthrough("RemoveInbound", ctx, r.(*RawBytes))
			})},
			{MethodName: "AlterInbound", Handler: unary("AlterInbound", func(ctx context.Context, r any) (any, error) { return srv.AlterInbound(ctx, r.(*AlterInboundRequest)) })},
			{MethodName: "ListInbounds", Handler: unary("ListInbounds", func(ctx context.Context, r any) (any, error) {
				return srv.Passthrough("ListInbounds", ctx, r.(*RawBytes))
			})},
			{MethodName: "GetInboundUsers", Handler: unary("GetInboundUsers", func(ctx context.Context, r any) (any, error) {
				return srv.GetInboundUsers(ctx, r.(*GetInboundUserRequest))
			})},
			{MethodName: "GetInboundUsersCount", Handler: unary("GetInboundUsersCount", func(ctx context.Context, r any) (any, error) {
				return srv.GetInboundUsersCount(ctx, r.(*GetInboundUserRequest))
			})},
			{MethodName: "AddOutbound", Handler: unary("AddOutbound", func(ctx context.Context, r any) (any, error) {
				return srv.Passthrough("AddOutbound", ctx, r.(*RawBytes))
			})},
			{MethodName: "RemoveOutbound", Handler: unary("RemoveOutbound", func(ctx context.Context, r any) (any, error) {
				return srv.Passthrough("RemoveOutbound", ctx, r.(*RawBytes))
			})},
			{MethodName: "AlterOutbound", Handler: unary("AlterOutbound", func(ctx context.Context, r any) (any, error) {
				return srv.Passthrough("AlterOutbound", ctx, r.(*RawBytes))
			})},
			{MethodName: "ListOutbounds", Handler: unary("ListOutbounds", func(ctx context.Context, r any) (any, error) {
				return srv.Passthrough("ListOutbounds", ctx, r.(*RawBytes))
			})},
		},
		Metadata: "xray/app/proxyman/command/command.proto",
	}, srv)
}

type methodReq struct {
	method string
	msg    any
}

func (m *methodReq) MarshalWire() ([]byte, error) { return nil, nil }

func (m *methodReq) UnmarshalWire(data []byte) error {
	switch m.method {
	case "AlterInbound":
		var r AlterInboundRequest
		if err := r.UnmarshalWire(data); err != nil {
			return err
		}
		m.msg = &r
	case "GetInboundUsers", "GetInboundUsersCount":
		var r GetInboundUserRequest
		if err := r.UnmarshalWire(data); err != nil {
			return err
		}
		m.msg = &r
	default:
		if m.msg == nil {
			m.msg = &RawBytes{}
		}
		raw := m.msg.(*RawBytes)
		raw.Data = append([]byte(nil), data...)
	}
	return nil
}

// RewriteAddInboundReqEmail rewrites client emails inside an AddInboundRequest
// (field 1: InboundHandlerConfig -> field 3: proxy_settings -> field 2: value -> field 1 or 3: users).
func RewriteAddInboundReqEmail(data []byte, inboundTag string, rewrite func(tag, email string) string) ([]byte, error) {
	tag := inboundTag
	if tag == "" {
		scan := data
		for len(scan) > 0 {
			num, typ, n := protowire.ConsumeTag(scan)
			if n < 0 {
				break
			}
			scan = scan[n:]
			if num == 1 && typ == protowire.BytesType {
				cfgBytes, m := protowire.ConsumeBytes(scan)
				if m < 0 {
					break
				}
				tag = extractTagFromHandlerConfig(cfgBytes)
				break
			}
			next, err := skipUnknownField(scan, num, typ)
			if err != nil {
				break
			}
			scan = next
		}
	}
	if tag == "" {
		return data, nil
	}

	var out []byte
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		rawTag := data[:n]
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			cfgBytes, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			data = data[m:]
			updatedCfg, err := rewriteHandlerConfigClients(cfgBytes, tag, rewrite)
			if err != nil {
				return nil, err
			}
			out = append(out, rawTag...)
			out = protowire.AppendBytes(out, updatedCfg)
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

func extractTagFromHandlerConfig(data []byte) string {
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return ""
		}
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			s, m := protowire.ConsumeString(data)
			if m < 0 {
				return ""
			}
			return s
		}
		next, err := skipUnknownField(data, num, typ)
		if err != nil {
			return ""
		}
		data = next
	}
	return ""
}

func rewriteHandlerConfigClients(data []byte, tag string, rewrite func(tag, email string) string) ([]byte, error) {
	var out []byte
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		rawTag := data[:n]
		data = data[n:]
		// InboundHandlerConfig field 3 is proxy_settings (TypedMessage) per xray/app/proxyman/config.proto.
		if num == 3 && typ == protowire.BytesType {
			tmBytes, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			data = data[m:]
			updatedTM, err := rewriteTypedMessageClients(tmBytes, tag, rewrite)
			if err != nil {
				return nil, err
			}
			out = append(out, rawTag...)
			out = protowire.AppendBytes(out, updatedTM)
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

func rewriteTypedMessageClients(data []byte, tag string, rewrite func(tag, email string) string) ([]byte, error) {
	var out []byte
	var typeName string
	scan := data
	for len(scan) > 0 {
		num, typ, n := protowire.ConsumeTag(scan)
		if n < 0 {
			break
		}
		scan = scan[n:]
		if num == 1 && typ == protowire.BytesType {
			s, m := protowire.ConsumeString(scan)
			if m < 0 {
				break
			}
			typeName = s
			break
		}
		next, err := skipUnknownField(scan, num, typ)
		if err != nil {
			break
		}
		scan = next
	}
	usersField := serverConfigUsersFieldNumber(typeName)

	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		rawTag := data[:n]
		data = data[n:]
		if num == 2 && typ == protowire.BytesType {
			valBytes, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			data = data[m:]
			updatedVal, err := rewriteServerConfigClients(valBytes, tag, usersField, rewrite)
			if err != nil {
				return nil, err
			}
			out = append(out, rawTag...)
			out = protowire.AppendBytes(out, updatedVal)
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

func serverConfigUsersFieldNumber(typeName string) protowire.Number {
	if typeName == "xray.proxy.shadowsocks_2022.MultiUserServerConfig" {
		return 3
	}
	return 1
}

func rewriteServerConfigClients(data []byte, tag string, usersField protowire.Number, rewrite func(tag, email string) string) ([]byte, error) {
	var out []byte
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		rawTag := data[:n]
		data = data[n:]
		if num == usersField && typ == protowire.BytesType {
			clientBytes, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return nil, protowire.ParseError(m)
			}
			data = data[m:]
			if email, ok := DecodeUserEmail(clientBytes); ok && email != "" {
				rewritten := rewrite(tag, email)
				if rewritten != email {
					updated, _, err := RewriteUserEmail(clientBytes, rewritten)
					if err != nil {
						return nil, err
					}
					out = append(out, rawTag...)
					out = protowire.AppendBytes(out, updated)
					continue
				}
			}
			out = append(out, rawTag...)
			out = protowire.AppendBytes(out, clientBytes)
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
