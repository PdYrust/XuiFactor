package grpcpb

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const RoutingServiceName = "xray.app.router.command.RoutingService"

type RoutingServiceServer interface {
	TestRoute(context.Context, *RawBytes) (*RawBytes, error)
	GetBalancerInfo(context.Context, *RawBytes) (*RawBytes, error)
	OverrideBalancerTarget(context.Context, *RawBytes) (*RawBytes, error)
	AddRule(context.Context, *RawBytes) (*RawBytes, error)
	RemoveRule(context.Context, *RawBytes) (*RawBytes, error)
	ListRule(context.Context, *RawBytes) (*RawBytes, error)
	SubscribeRoutingStats(grpc.ServerStream) error
}

type RoutingServiceClient interface {
	TestRoute(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
	GetBalancerInfo(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
	OverrideBalancerTarget(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
	AddRule(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
	RemoveRule(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
	ListRule(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
	SubscribeRoutingStats(ctx context.Context, opts ...grpc.CallOption) (grpc.ClientStream, error)
}

type UnimplementedRoutingServiceServer struct{}

func (UnimplementedRoutingServiceServer) TestRoute(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, status.Error(codes.Unimplemented, "TestRoute not implemented")
}
func (UnimplementedRoutingServiceServer) GetBalancerInfo(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, status.Error(codes.Unimplemented, "GetBalancerInfo not implemented")
}
func (UnimplementedRoutingServiceServer) OverrideBalancerTarget(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, status.Error(codes.Unimplemented, "OverrideBalancerTarget not implemented")
}
func (UnimplementedRoutingServiceServer) AddRule(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, status.Error(codes.Unimplemented, "AddRule not implemented")
}
func (UnimplementedRoutingServiceServer) RemoveRule(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, status.Error(codes.Unimplemented, "RemoveRule not implemented")
}
func (UnimplementedRoutingServiceServer) ListRule(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, status.Error(codes.Unimplemented, "ListRule not implemented")
}
func (UnimplementedRoutingServiceServer) SubscribeRoutingStats(grpc.ServerStream) error {
	return status.Error(codes.Unimplemented, "SubscribeRoutingStats not implemented")
}

type routingClient struct{ cc grpc.ClientConnInterface }

func NewRoutingServiceClient(cc grpc.ClientConnInterface) RoutingServiceClient {
	return &routingClient{cc: cc}
}

func (c *routingClient) TestRoute(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.router.command.RoutingService/TestRoute", in, out, opts...)
	return out, err
}

func (c *routingClient) GetBalancerInfo(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.router.command.RoutingService/GetBalancerInfo", in, out, opts...)
	return out, err
}

func (c *routingClient) OverrideBalancerTarget(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.router.command.RoutingService/OverrideBalancerTarget", in, out, opts...)
	return out, err
}

func (c *routingClient) AddRule(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.router.command.RoutingService/AddRule", in, out, opts...)
	return out, err
}

func (c *routingClient) RemoveRule(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.router.command.RoutingService/RemoveRule", in, out, opts...)
	return out, err
}

func (c *routingClient) ListRule(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.router.command.RoutingService/ListRule", in, out, opts...)
	return out, err
}

func (c *routingClient) SubscribeRoutingStats(ctx context.Context, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	desc := &grpc.StreamDesc{
		StreamName:    "SubscribeRoutingStats",
		ServerStreams: true,
	}
	return c.cc.NewStream(ctx, desc, "/xray.app.router.command.RoutingService/SubscribeRoutingStats", opts...)
}

func RegisterRoutingServiceServer(s grpc.ServiceRegistrar, srv RoutingServiceServer) {
	unary := func(method string, fn func(context.Context, *RawBytes) (*RawBytes, error)) grpc.MethodHandler {
		return func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			in := new(RawBytes)
			if err := dec(in); err != nil {
				return nil, err
			}
			if interceptor == nil {
				return fn(ctx, in)
			}
			info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.router.command.RoutingService/" + method}
			return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
				return fn(ctx, req.(*RawBytes))
			})
		}
	}
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: RoutingServiceName,
		HandlerType: (*RoutingServiceServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "TestRoute", Handler: unary("TestRoute", srv.TestRoute)},
			{MethodName: "GetBalancerInfo", Handler: unary("GetBalancerInfo", srv.GetBalancerInfo)},
			{MethodName: "OverrideBalancerTarget", Handler: unary("OverrideBalancerTarget", srv.OverrideBalancerTarget)},
			{MethodName: "AddRule", Handler: unary("AddRule", srv.AddRule)},
			{MethodName: "RemoveRule", Handler: unary("RemoveRule", srv.RemoveRule)},
			{MethodName: "ListRule", Handler: unary("ListRule", srv.ListRule)},
		},
		Streams: []grpc.StreamDesc{
			{StreamName: "SubscribeRoutingStats", Handler: func(_ any, stream grpc.ServerStream) error {
				return srv.SubscribeRoutingStats(stream)
			}, ServerStreams: true},
		},
		Metadata: "xray/app/router/command/command.proto",
	}, srv)
}
