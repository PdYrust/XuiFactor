package grpcpb

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const RoutingServiceName = "xray.app.router.command.RoutingService"

type RoutingServiceServer interface {
	TestRoute(context.Context, *RawMessage) (*RawMessage, error)
	SubscribeRoutingStats(grpc.ServerStream) error
}

type RoutingServiceClient interface {
	TestRoute(ctx context.Context, in *RawMessage, opts ...grpc.CallOption) (*RawMessage, error)
	SubscribeRoutingStats(ctx context.Context, opts ...grpc.CallOption) (grpc.ClientStream, error)
}

type UnimplementedRoutingServiceServer struct{}

func (UnimplementedRoutingServiceServer) TestRoute(context.Context, *RawMessage) (*RawMessage, error) {
	return nil, status.Error(codes.Unimplemented, "TestRoute not implemented")
}
func (UnimplementedRoutingServiceServer) SubscribeRoutingStats(grpc.ServerStream) error {
	return status.Error(codes.Unimplemented, "SubscribeRoutingStats not implemented")
}

type routingClient struct{ cc grpc.ClientConnInterface }

func NewRoutingServiceClient(cc grpc.ClientConnInterface) RoutingServiceClient {
	return &routingClient{cc: cc}
}

func (c *routingClient) TestRoute(ctx context.Context, in *RawMessage, opts ...grpc.CallOption) (*RawMessage, error) {
	out := new(RawMessage)
	err := c.cc.Invoke(ctx, "/xray.app.router.command.RoutingService/TestRoute", in, out, opts...)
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
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: RoutingServiceName,
		HandlerType: (*RoutingServiceServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "TestRoute", Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(RawMessage)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.TestRoute(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.router.command.RoutingService/TestRoute"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.TestRoute(ctx, req.(*RawMessage))
				})
			}},
		},
		Streams: []grpc.StreamDesc{
			{StreamName: "SubscribeRoutingStats", Handler: func(_ any, stream grpc.ServerStream) error {
				return srv.SubscribeRoutingStats(stream)
			}, ServerStreams: true},
		},
		Metadata: "xray/app/router/command/command.proto",
	}, srv)
}
