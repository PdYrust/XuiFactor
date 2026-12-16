package grpcpb

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protowire"
)

const StatsServiceName = "xray.app.stats.command.StatsService"

type Stat struct {
	Name  string
	Value int64
}

func (s *Stat) MarshalWire() ([]byte, error) {
	if s == nil {
		return nil, nil
	}
	var dst []byte
	dst = appendStringField(dst, 1, s.Name)
	dst = appendInt64Field(dst, 2, s.Value)
	return dst, nil
}

func (s *Stat) UnmarshalWire(data []byte) error {
	*s = Stat{}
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
			s.Name = v
			data = data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			s.Value = int64(v)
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

type QueryStatsRequest struct {
	Pattern  string
	Reset    bool
	Patterns []string
	Regexp   bool
}

func (r *QueryStatsRequest) MarshalWire() ([]byte, error) {
	var dst []byte
	dst = appendStringField(dst, 1, r.Pattern)
	dst = appendBoolField(dst, 2, r.Reset)
	for _, p := range r.Patterns {
		dst = appendStringField(dst, 3, p)
	}
	dst = appendBoolField(dst, 4, r.Regexp)
	return dst, nil
}

func (r *QueryStatsRequest) UnmarshalWire(data []byte) error {
	*r = QueryStatsRequest{}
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
			r.Pattern = v
			data = data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Reset = v != 0
			data = data[m:]
		case num == 3 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Patterns = append(r.Patterns, v)
			data = data[m:]
		case num == 4 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Regexp = v != 0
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

type QueryStatsResponse struct {
	Stat []*Stat
}

func (r *QueryStatsResponse) MarshalWire() ([]byte, error) {
	var dst []byte
	for _, st := range r.Stat {
		b, err := st.MarshalWire()
		if err != nil {
			return nil, err
		}
		dst = appendBytesField(dst, 1, b)
	}
	return dst, nil
}

func (r *QueryStatsResponse) UnmarshalWire(data []byte) error {
	*r = QueryStatsResponse{}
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
			var st Stat
			if err := st.UnmarshalWire(b); err != nil {
				return err
			}
			r.Stat = append(r.Stat, &st)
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

type GetStatsRequest struct {
	Name  string
	Reset bool
}

func (r *GetStatsRequest) MarshalWire() ([]byte, error) {
	var dst []byte
	dst = appendStringField(dst, 1, r.Name)
	dst = appendBoolField(dst, 2, r.Reset)
	return dst, nil
}

func (r *GetStatsRequest) UnmarshalWire(data []byte) error {
	*r = GetStatsRequest{}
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
			r.Name = v
			data = data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Reset = v != 0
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

type GetStatsResponse struct {
	Stat *Stat
}

func (r *GetStatsResponse) MarshalWire() ([]byte, error) {
	b, err := r.Stat.MarshalWire()
	if err != nil || len(b) == 0 {
		return nil, err
	}
	return appendBytesField(nil, 1, b), nil
}

func (r *GetStatsResponse) UnmarshalWire(data []byte) error {
	*r = GetStatsResponse{}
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
			var st Stat
			if err := st.UnmarshalWire(b); err != nil {
				return err
			}
			r.Stat = &st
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

type OnlineIPEntry struct {
	Ip       string
	LastSeen int64
}

func (e *OnlineIPEntry) MarshalWire() ([]byte, error) {
	var dst []byte
	dst = appendStringField(dst, 1, e.Ip)
	dst = appendInt64Field(dst, 2, e.LastSeen)
	return dst, nil
}

func (e *OnlineIPEntry) UnmarshalWire(data []byte) error {
	*e = OnlineIPEntry{}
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
			e.Ip = v
			data = data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			e.LastSeen = int64(v)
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

type TrafficUserStat struct {
	Uplink   int64
	Downlink int64
}

func (t *TrafficUserStat) MarshalWire() ([]byte, error) {
	if t == nil {
		return nil, nil
	}
	var dst []byte
	dst = appendInt64Field(dst, 1, t.Uplink)
	dst = appendInt64Field(dst, 2, t.Downlink)
	return dst, nil
}

func (t *TrafficUserStat) UnmarshalWire(data []byte) error {
	*t = TrafficUserStat{}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			t.Uplink = int64(v)
			data = data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			t.Downlink = int64(v)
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

type UserStat struct {
	Email   string
	Ips     []*OnlineIPEntry
	Traffic *TrafficUserStat
}

func (u *UserStat) MarshalWire() ([]byte, error) {
	var dst []byte
	dst = appendStringField(dst, 1, u.Email)
	for _, ip := range u.Ips {
		b, err := ip.MarshalWire()
		if err != nil {
			return nil, err
		}
		dst = appendBytesField(dst, 2, b)
	}
	if u.Traffic != nil {
		b, err := u.Traffic.MarshalWire()
		if err != nil {
			return nil, err
		}
		dst = appendBytesField(dst, 3, b)
	}
	return dst, nil
}

func (u *UserStat) UnmarshalWire(data []byte) error {
	*u = UserStat{}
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
			u.Email = v
			data = data[m:]
		case num == 2 && typ == protowire.BytesType:
			b, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			var entry OnlineIPEntry
			if err := entry.UnmarshalWire(b); err != nil {
				return err
			}
			u.Ips = append(u.Ips, &entry)
			data = data[m:]
		case num == 3 && typ == protowire.BytesType:
			b, m := protowire.ConsumeBytes(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			var tr TrafficUserStat
			if err := tr.UnmarshalWire(b); err != nil {
				return err
			}
			u.Traffic = &tr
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

type GetUsersStatsRequest struct {
	IncludeTraffic bool
	Reset          bool
}

func (r *GetUsersStatsRequest) MarshalWire() ([]byte, error) {
	var dst []byte
	dst = appendBoolField(dst, 1, r.IncludeTraffic)
	dst = appendBoolField(dst, 2, r.Reset)
	return dst, nil
}

func (r *GetUsersStatsRequest) UnmarshalWire(data []byte) error {
	*r = GetUsersStatsRequest{}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.IncludeTraffic = v != 0
			data = data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return protowire.ParseError(m)
			}
			r.Reset = v != 0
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

type GetUsersStatsResponse struct {
	Users []*UserStat
}

func (r *GetUsersStatsResponse) MarshalWire() ([]byte, error) {
	var dst []byte
	for _, u := range r.Users {
		b, err := u.MarshalWire()
		if err != nil {
			return nil, err
		}
		dst = appendBytesField(dst, 1, b)
	}
	return dst, nil
}

func (r *GetUsersStatsResponse) UnmarshalWire(data []byte) error {
	*r = GetUsersStatsResponse{}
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
			var u UserStat
			if err := u.UnmarshalWire(b); err != nil {
				return err
			}
			r.Users = append(r.Users, &u)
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

type GetAllOnlineUsersRequest struct{}

func (r *GetAllOnlineUsersRequest) MarshalWire() ([]byte, error) { return nil, nil }
func (r *GetAllOnlineUsersRequest) UnmarshalWire([]byte) error   { return nil }

type GetAllOnlineUsersResponse struct {
	Users []string
}

func (r *GetAllOnlineUsersResponse) MarshalWire() ([]byte, error) {
	var dst []byte
	for _, u := range r.Users {
		dst = appendStringField(dst, 1, u)
	}
	return dst, nil
}

func (r *GetAllOnlineUsersResponse) UnmarshalWire(data []byte) error {
	*r = GetAllOnlineUsersResponse{}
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
			r.Users = append(r.Users, v)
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

type StatsServiceServer interface {
	GetStats(context.Context, *GetStatsRequest) (*GetStatsResponse, error)
	GetStatsOnline(context.Context, *GetStatsRequest) (*GetStatsResponse, error)
	QueryStats(context.Context, *QueryStatsRequest) (*QueryStatsResponse, error)
	GetSysStats(context.Context, *RawBytes) (*RawBytes, error)
	GetStatsOnlineIpList(context.Context, *RawBytes) (*RawBytes, error)
	GetAllOnlineUsers(context.Context, *GetAllOnlineUsersRequest) (*GetAllOnlineUsersResponse, error)
	GetUsersStats(context.Context, *GetUsersStatsRequest) (*GetUsersStatsResponse, error)
}

type StatsServiceClient interface {
	GetStats(ctx context.Context, in *GetStatsRequest, opts ...grpc.CallOption) (*GetStatsResponse, error)
	GetStatsOnline(ctx context.Context, in *GetStatsRequest, opts ...grpc.CallOption) (*GetStatsResponse, error)
	QueryStats(ctx context.Context, in *QueryStatsRequest, opts ...grpc.CallOption) (*QueryStatsResponse, error)
	GetSysStats(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
	GetStatsOnlineIpList(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error)
	GetAllOnlineUsers(ctx context.Context, in *GetAllOnlineUsersRequest, opts ...grpc.CallOption) (*GetAllOnlineUsersResponse, error)
	GetUsersStats(ctx context.Context, in *GetUsersStatsRequest, opts ...grpc.CallOption) (*GetUsersStatsResponse, error)
}

type statsClient struct{ cc grpc.ClientConnInterface }

func NewStatsServiceClient(cc grpc.ClientConnInterface) StatsServiceClient {
	return &statsClient{cc: cc}
}

func (c *statsClient) GetStats(ctx context.Context, in *GetStatsRequest, opts ...grpc.CallOption) (*GetStatsResponse, error) {
	out := new(GetStatsResponse)
	err := c.cc.Invoke(ctx, "/xray.app.stats.command.StatsService/GetStats", in, out, opts...)
	return out, err
}

func (c *statsClient) GetStatsOnline(ctx context.Context, in *GetStatsRequest, opts ...grpc.CallOption) (*GetStatsResponse, error) {
	out := new(GetStatsResponse)
	err := c.cc.Invoke(ctx, "/xray.app.stats.command.StatsService/GetStatsOnline", in, out, opts...)
	return out, err
}

func (c *statsClient) QueryStats(ctx context.Context, in *QueryStatsRequest, opts ...grpc.CallOption) (*QueryStatsResponse, error) {
	out := new(QueryStatsResponse)
	err := c.cc.Invoke(ctx, "/xray.app.stats.command.StatsService/QueryStats", in, out, opts...)
	return out, err
}

func (c *statsClient) GetSysStats(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.stats.command.StatsService/GetSysStats", in, out, opts...)
	return out, err
}

func (c *statsClient) GetStatsOnlineIpList(ctx context.Context, in *RawBytes, opts ...grpc.CallOption) (*RawBytes, error) {
	out := new(RawBytes)
	err := c.cc.Invoke(ctx, "/xray.app.stats.command.StatsService/GetStatsOnlineIpList", in, out, opts...)
	return out, err
}

func (c *statsClient) GetAllOnlineUsers(ctx context.Context, in *GetAllOnlineUsersRequest, opts ...grpc.CallOption) (*GetAllOnlineUsersResponse, error) {
	out := new(GetAllOnlineUsersResponse)
	err := c.cc.Invoke(ctx, "/xray.app.stats.command.StatsService/GetAllOnlineUsers", in, out, opts...)
	return out, err
}

func (c *statsClient) GetUsersStats(ctx context.Context, in *GetUsersStatsRequest, opts ...grpc.CallOption) (*GetUsersStatsResponse, error) {
	out := new(GetUsersStatsResponse)
	err := c.cc.Invoke(ctx, "/xray.app.stats.command.StatsService/GetUsersStats", in, out, opts...)
	return out, err
}

type UnimplementedStatsServiceServer struct{}

func (UnimplementedStatsServiceServer) GetStats(context.Context, *GetStatsRequest) (*GetStatsResponse, error) {
	return nil, grpc.Errorf(12, "GetStats not implemented")
}
func (UnimplementedStatsServiceServer) GetStatsOnline(context.Context, *GetStatsRequest) (*GetStatsResponse, error) {
	return nil, grpc.Errorf(12, "GetStatsOnline not implemented")
}
func (UnimplementedStatsServiceServer) QueryStats(context.Context, *QueryStatsRequest) (*QueryStatsResponse, error) {
	return nil, grpc.Errorf(12, "QueryStats not implemented")
}
func (UnimplementedStatsServiceServer) GetSysStats(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, grpc.Errorf(12, "GetSysStats not implemented")
}
func (UnimplementedStatsServiceServer) GetStatsOnlineIpList(context.Context, *RawBytes) (*RawBytes, error) {
	return nil, grpc.Errorf(12, "GetStatsOnlineIpList not implemented")
}
func (UnimplementedStatsServiceServer) GetAllOnlineUsers(context.Context, *GetAllOnlineUsersRequest) (*GetAllOnlineUsersResponse, error) {
	return nil, grpc.Errorf(12, "GetAllOnlineUsers not implemented")
}
func (UnimplementedStatsServiceServer) GetUsersStats(context.Context, *GetUsersStatsRequest) (*GetUsersStatsResponse, error) {
	return nil, grpc.Errorf(12, "GetUsersStats not implemented")
}

func RegisterStatsServiceServer(s grpc.ServiceRegistrar, srv StatsServiceServer) {
	s.RegisterService(&grpc.ServiceDesc{
		ServiceName: StatsServiceName,
		HandlerType: (*StatsServiceServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "GetStats", Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(GetStatsRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.GetStats(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.stats.command.StatsService/GetStats"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.GetStats(ctx, req.(*GetStatsRequest))
				})
			}},
			{MethodName: "GetStatsOnline", Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(GetStatsRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.GetStatsOnline(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.stats.command.StatsService/GetStatsOnline"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.GetStatsOnline(ctx, req.(*GetStatsRequest))
				})
			}},
			{MethodName: "QueryStats", Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(QueryStatsRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.QueryStats(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.stats.command.StatsService/QueryStats"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.QueryStats(ctx, req.(*QueryStatsRequest))
				})
			}},
			{MethodName: "GetSysStats", Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(RawBytes)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.GetSysStats(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.stats.command.StatsService/GetSysStats"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.GetSysStats(ctx, req.(*RawBytes))
				})
			}},
			{MethodName: "GetStatsOnlineIpList", Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(RawBytes)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.GetStatsOnlineIpList(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.stats.command.StatsService/GetStatsOnlineIpList"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.GetStatsOnlineIpList(ctx, req.(*RawBytes))
				})
			}},
			{MethodName: "GetAllOnlineUsers", Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(GetAllOnlineUsersRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.GetAllOnlineUsers(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.stats.command.StatsService/GetAllOnlineUsers"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.GetAllOnlineUsers(ctx, req.(*GetAllOnlineUsersRequest))
				})
			}},
			{MethodName: "GetUsersStats", Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(GetUsersStatsRequest)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.GetUsersStats(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/xray.app.stats.command.StatsService/GetUsersStats"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.GetUsersStats(ctx, req.(*GetUsersStatsRequest))
				})
			}},
		},
		Metadata: "xray/app/stats/command/command.proto",
	}, srv)
}

func MatchStatPattern(name, pattern string) bool {
	return pattern == "" || strings.Contains(name, pattern)
}
