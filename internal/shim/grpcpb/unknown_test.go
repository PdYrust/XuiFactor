package grpcpb

import (
	"context"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestUnknownServiceHandlerPassesThroughStandardProtoClient(t *testing.T) {
	// Backend echoes back full method + payload using standard protobuf codec ("proto").
	backendLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backendLn.Close()

	backendCC, err := grpc.NewClient(backendLn.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer backendCC.Close()

	backendSrv := grpc.NewServer(
		grpc.ForceServerCodec(ServerCodec()),
		grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
			method, ok := grpc.MethodFromServerStream(stream)
			if !ok {
				return grpc.Errorf(13, "no method")
			}
			var req wrapperspb.StringValue
			if err := stream.RecvMsg(&req); err != nil {
				return err
			}
			var replyWire []byte
			replyWire = protowire.AppendTag(replyWire, 1, protowire.BytesType)
			replyWire = protowire.AppendString(replyWire, method+":"+req.Value)
			return stream.SendMsg(&RawBytes{Data: replyWire})
		}),
	)
	go func() { _ = backendSrv.Serve(backendLn) }()
	defer backendSrv.Stop()

	frontLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer frontLn.Close()

	frontSrv := grpc.NewServer(
		grpc.ForceServerCodec(ServerCodec()),
		grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
			return ProxyUnknownStream(stream, backendCC)
		}),
	)
	go func() { _ = frontSrv.Serve(frontLn) }()
	defer frontSrv.Stop()

	// Standard protobuf client (exact same setup as 3x-ui's XrayAPI.Init: no custom CallContentSubtype!).
	clientConn, err := grpc.NewClient(frontLn.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()

	// 1. Arbitrary unknown service/method passes through transparently!
	var out wrapperspb.StringValue
	err = clientConn.Invoke(context.Background(), "/xray.app.some.future.Service/DoWork",
		&wrapperspb.StringValue{Value: "hello"},
		&out,
	)
	if err != nil {
		t.Fatalf("unknown service passthrough failed: %v", err)
	}
	if out.Value != "/xray.app.some.future.Service/DoWork:hello" {
		t.Fatalf("reply = %q", out.Value)
	}

	// 2. RoutingService methods all forward without Unimplemented!
	for _, method := range []string{
		"/xray.app.router.command.RoutingService/TestRoute",
		"/xray.app.router.command.RoutingService/GetBalancerInfo",
		"/xray.app.router.command.RoutingService/OverrideBalancerTarget",
		"/xray.app.router.command.RoutingService/AddRule",
		"/xray.app.router.command.RoutingService/RemoveRule",
		"/xray.app.router.command.RoutingService/ListRule",
	} {
		var resp wrapperspb.StringValue
		if err := clientConn.Invoke(context.Background(), method, &wrapperspb.StringValue{Value: "ok"}, &resp); err != nil {
			t.Fatalf("method %s failed: %v", method, err)
		}
		if resp.Value != method+":ok" {
			t.Fatalf("method %s unexpected response %q", method, resp.Value)
		}
	}
}
