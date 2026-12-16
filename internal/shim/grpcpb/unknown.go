package grpcpb

import (
	"io"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ProxyUnknownStream transparently forwards any gRPC stream for a service or
// method the shim does not intercept to the real Xray backend.
func ProxyUnknownStream(front grpc.ServerStream, backend grpc.ClientConnInterface) error {
	method, ok := grpc.MethodFromServerStream(front)
	if !ok {
		return status.Error(codes.Internal, "unknown stream method")
	}
	desc := &grpc.StreamDesc{
		StreamName:    "proxied",
		ServerStreams: true,
		ClientStreams: true,
	}
	backendStream, err := backend.NewStream(front.Context(), desc, method)
	if err != nil {
		return err
	}

	go func() {
		defer func() { _ = backendStream.CloseSend() }()
		for {
			var msg RawBytes
			if err := front.RecvMsg(&msg); err != nil {
				return
			}
			if err := backendStream.SendMsg(&msg); err != nil {
				return
			}
		}
	}()

	for {
		var msg RawBytes
		if err := backendStream.RecvMsg(&msg); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if err := front.SendMsg(&msg); err != nil {
			return err
		}
	}
}
