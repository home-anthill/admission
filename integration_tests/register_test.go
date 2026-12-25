package integration_tests

import (
	"admission/api"
	"admission/api/grpc/register"
	"admission/db"
	"admission/initialization"
	"admission/models"
	"admission/testutils"
	"admission/utils"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"
	"google.golang.org/grpc"
)

var onlineChannel = "online"

var dbGithubUserTestmock = models.GitHub{
	ID:        123456,
	Login:     "Test",
	Name:      "Test Test",
	Email:     "test@test.com",
	AvatarURL: "https://avatars.githubusercontent.com/u/123456?v=4",
}

type registerGrpcStub struct {
	register.UnimplementedRegistrationServer
	ctx      context.Context
	logger   *zap.SugaredLogger
	calls    atomic.Int32
	arrivals chan<- struct{}
	barrier  <-chan struct{}
}

func newRegisterGrpc(ctx context.Context, logger *zap.SugaredLogger) *registerGrpcStub {
	return &registerGrpcStub{
		ctx:    ctx,
		logger: logger,
	}
}

func floatPtr(v float64) *float64 {
	return &v
}

func validBoolSpec() api.SpecReq {
	return api.SpecReq{Format: models.Bool}
}

func validTemperatureSpec() api.SpecReq {
	return api.SpecReq{
		Format: models.Float,
		Min:    floatPtr(-40),
		Max:    floatPtr(200),
		Step:   floatPtr(0.01),
	}
}

func validThermostatModeSpec() api.SpecReq {
	return api.SpecReq{
		Format: models.Float,
		Min:    floatPtr(-1.0),
		Max:    floatPtr(2.0),
		Step:   floatPtr(1.0),
	}
}

func (handler *registerGrpcStub) Register(ctx context.Context, in *register.RegisterRequest) (*register.RegisterReply, error) {
	handler.calls.Add(1)
	if handler.arrivals != nil {
		handler.arrivals <- struct{}{}
		select {
		case <-handler.barrier:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	fmt.Printf("register_test - Register - received = %#v\n", in)
	return &register.RegisterReply{Status: strconv.FormatInt(http.StatusOK, 10), Message: "Inserted"}, nil
}

var _ = Describe("Register", func() {
	var ctx context.Context
	var logger *zap.SugaredLogger
	var router *gin.Engine
	var client *mongo.Client
	var collProfiles *mongo.Collection
	var collDevices *mongo.Collection
	var grpcMockServer *grpc.Server
	var grpcStub *registerGrpcStub
	var httpMockServer *httptest.Server
	var oldGRPCURL string
	var oldGRPCURLSet bool

	currentDate := time.Now()
	profile := models.Profile{
		ID:         bson.NewObjectID(),
		Github:     dbGithubUserTestmock,
		APIToken:   uuid.NewString(),
		Homes:      []bson.ObjectID{}, // empty slice of ObjectIDs
		Devices:    []bson.ObjectID{}, // empty slice of ObjectIDs
		CreatedAt:  currentDate,
		ModifiedAt: currentDate,
	}
	keepAliveHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"alive": true}]`))
	})
	registerHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"id": 123412341234123412341234, "code": 200}]`))
	})

	BeforeEach(func() {
		ctx = context.Background()

		// Bind the mock gRPC listener before building the router. NewRegister
		// reads GRPC_URL during initialization.Start(), so GRPC_URL must point
		// to this exact listener before Start runs. Use 127.0.0.1 and an
		// ephemeral port to avoid localhost IPv4/IPv6 ambiguity and fixed-port
		// collisions between specs.
		grpcListener, errGrpc := net.Listen("tcp", "127.0.0.1:0")
		Expect(errGrpc).ShouldNot(HaveOccurred())

		// Save and restore GRPC_URL because this test overrides process-wide env.
		// The override must happen after the listener is bound, but before
		// initialization.Start() constructs the API handlers.
		oldGRPCURL, oldGRPCURLSet = os.LookupEnv("GRPC_URL")
		err := os.Setenv("GRPC_URL", grpcListener.Addr().String())
		Expect(err).ShouldNot(HaveOccurred())

		logger, router, client, err = initialization.Start()
		Expect(err).ShouldNot(HaveOccurred())
		defer logger.Sync()
		apiTokenHash, err := utils.HashAPIToken(profile.APIToken)
		Expect(err).ToNot(HaveOccurred())
		profile.APITokenHash = apiTokenHash
		profile.APITokenEncrypted, err = utils.EncryptAPIToken(profile.APIToken)
		Expect(err).ShouldNot(HaveOccurred())

		collProfiles = db.GetCollections(client).Profiles
		collDevices = db.GetCollections(client).Devices
		testutils.EnsureCollections(ctx, client, "api-server-test")

		err = os.Setenv("LIMIT_TO_USER_EMAILS", "test@test.com")
		Expect(err).ShouldNot(HaveOccurred())

		// --------- start a gRPC server ---------
		grpcMockServer = grpc.NewServer()
		grpcStub = newRegisterGrpc(ctx, logger)
		register.RegisterRegistrationServer(grpcMockServer, grpcStub)
		logger.Infof("register_test - gRPC client listening at %s", grpcListener.Addr().String())
		go func() {
			defer GinkgoRecover()
			errGrpc := grpcMockServer.Serve(grpcListener)
			// Stop() in AfterEach makes Serve return grpc.ErrServerStopped. That is
			// normal cleanup, not a test failure; report only unexpected serve errors.
			if errGrpc != nil && !errors.Is(errGrpc, grpc.ErrServerStopped) {
				Fail(fmt.Sprintf("gRPC mock server failed: %v", errGrpc))
			}
		}()

		// --------- start an HTTP server ---------
		//registerResponse := `[{"id": 123412341234123412341234, "code": 200}]`
		mux := http.NewServeMux()
		mux.HandleFunc("/keepalive/", keepAliveHandler)
		mux.HandleFunc("/sensors/register/temperature", registerHandler)
		mux.HandleFunc("/sensors/register/temperatureStatus", registerHandler)
		mux.HandleFunc("/sensors/register/humidity", registerHandler)
		mux.HandleFunc("/sensors/register/light", registerHandler)
		mux.HandleFunc("/sensors/register/motion", registerHandler)
		mux.HandleFunc("/sensors/register/airquality", registerHandler)
		mux.HandleFunc("/sensors/register/airpressure", registerHandler)
		mux.HandleFunc("/sensors/register/poweroutage", registerHandler)
		mux.HandleFunc("/sensors/register/mode", registerHandler)
		mux.HandleFunc("/sensors/register/online", registerHandler)
		httpListener, errHTTP := net.Listen("tcp", "localhost:8000")
		logger.Infof("register_test - HTTP client listening at %s", httpListener.Addr().String())
		Expect(errHTTP).ShouldNot(HaveOccurred())
		httpMockServer = httptest.NewUnstartedServer(mux)
		// NewUnstartedServer creates a httpListener, so we need to Close that
		// httpListener and replace it with the one we created.
		httpMockServer.Listener.Close()
		httpMockServer.Listener = httpListener
		httpMockServer.Start()
	})

	AfterEach(func() {
		grpcMockServer.Stop()
		httpMockServer.Close()
		testutils.DropAllCollections(ctx, collProfiles, collDevices)
		// Restore the process-wide GRPC_URL after this spec. Other integration
		// tests build their own routers from the environment and must not inherit
		// this spec's ephemeral mock address.
		if oldGRPCURLSet {
			err := os.Setenv("GRPC_URL", oldGRPCURL)
			Expect(err).ShouldNot(HaveOccurred())
		} else {
			err := os.Unsetenv("GRPC_URL")
			Expect(err).ShouldNot(HaveOccurred())
		}
	})

	Describe("calling register api", func() {
		Context("profile device limit", func() {
			seedProfile := func(count int) {
				seed := profile
				seed.Devices = make([]bson.ObjectID, count)
				for i := range seed.Devices {
					seed.Devices[i] = bson.NewObjectID()
				}
				Expect(testutils.InsertOne(ctx, collProfiles, seed)).To(Succeed())
			}
			requestDevice := func(mac string) *httptest.ResponseRecorder {
				payload := api.DeviceRegisterReq{
					Mac: mac, Model: "model", Manufacturer: "maker", APIToken: profile.APIToken,
					Features: []api.FeatureReq{{Type: models.Controller, Name: "on", Enable: true, Order: 1, Unit: "-", Spec: validBoolSpec()}},
				}
				body, err := json.Marshal(payload)
				Expect(err).ToNot(HaveOccurred())
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodPost, "/admission/register", bytes.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(recorder, request)
				return recorder
			}
			It("rejects device 101 before downstream calls", func() {
				seedProfile(api.MaxDevicesPerProfile)
				response := requestDevice("AA:BB:CC:DD:EE:01")
				Expect(response.Code).To(Equal(http.StatusConflict))
				Expect(response.Body.String()).To(ContainSubstring(api.ErrDeviceLimitReached.Error()))
				Expect(grpcStub.calls.Load()).To(BeZero())
				count, err := collDevices.CountDocuments(ctx, bson.M{})
				Expect(err).ToNot(HaveOccurred())
				Expect(count).To(BeZero())
			})
			It("admits device 100 and rejects the next device", func() {
				seedProfile(api.MaxDevicesPerProfile - 1)
				Expect(requestDevice("AA:BB:CC:DD:EE:01").Code).To(Equal(http.StatusOK))
				Expect(requestDevice("AA:BB:CC:DD:EE:02").Code).To(Equal(http.StatusConflict))
				var stored models.Profile
				Expect(collProfiles.FindOne(ctx, bson.M{"_id": profile.ID}).Decode(&stored)).To(Succeed())
				Expect(stored.Devices).To(HaveLen(api.MaxDevicesPerProfile))
				Expect(grpcStub.calls.Load()).To(Equal(int32(1)))
			})
			It("keeps concurrent registrations within the device limit", func() {
				seedProfile(api.MaxDevicesPerProfile - 1)
				arrivals := make(chan struct{}, 2)
				barrier := make(chan struct{})
				grpcStub.arrivals = arrivals
				grpcStub.barrier = barrier
				responses := make(chan int, 2)
				for _, mac := range []string{"AA:BB:CC:DD:EE:01", "AA:BB:CC:DD:EE:02"} {
					go func() { defer GinkgoRecover(); responses <- requestDevice(mac).Code }()
				}
				Eventually(arrivals, 3*time.Second).Should(Receive())
				Eventually(arrivals, 3*time.Second).Should(Receive())
				close(barrier)
				codes := make([]int, 0, 2)
				for range 2 {
					var code int
					Eventually(responses, 10*time.Second).Should(Receive(&code))
					codes = append(codes, code)
				}
				Expect(codes).To(ConsistOf(http.StatusOK, http.StatusConflict))
				var stored models.Profile
				Expect(collProfiles.FindOne(ctx, bson.M{"_id": profile.ID}).Decode(&stored)).To(Succeed())
				Expect(stored.Devices).To(HaveLen(api.MaxDevicesPerProfile))
				count, err := collDevices.CountDocuments(ctx, bson.M{})
				Expect(err).ToNot(HaveOccurred())
				Expect(count).To(Equal(int64(1)))
			})
			It("stores only one enrollment for concurrent requests with the same MAC", func() {
				seedProfile(0)
				arrivals := make(chan struct{}, 2)
				barrier := make(chan struct{})
				grpcStub.arrivals = arrivals
				grpcStub.barrier = barrier
				DeferCleanup(func() {
					select {
					case <-barrier:
					default:
						close(barrier)
					}
				})
				const mac = "AA:BB:CC:DD:EE:01"
				responses := make(chan int, 2)
				for range 2 {
					go func() { defer GinkgoRecover(); responses <- requestDevice(mac).Code }()
				}
				Eventually(arrivals, 3*time.Second).Should(Receive())
				Eventually(arrivals, 3*time.Second).Should(Receive())
				close(barrier)
				codes := make([]int, 0, 2)
				for range 2 {
					var code int
					Eventually(responses, 10*time.Second).Should(Receive(&code))
					codes = append(codes, code)
				}
				Expect(codes).To(ConsistOf(http.StatusOK, http.StatusConflict))
				count, err := collDevices.CountDocuments(ctx, bson.M{"profileOwnerId": profile.ID, "mac": mac})
				Expect(err).NotTo(HaveOccurred())
				Expect(count).To(Equal(int64(1)))
			})
		})
		When("registering a new device", func() {
			It("should uppercase MAC addresses before storage and duplicate detection", func() {
				Expect(testutils.InsertOne(ctx, collProfiles, profile)).To(Succeed())
				payload := api.DeviceRegisterReq{
					Mac: "aA:bb:CC:dd:EE:ff", Manufacturer: "maker", Model: "model",
					APIToken: profile.APIToken,
					Features: []api.FeatureReq{{Type: models.Controller, Name: "on", Enable: true, Order: 1, Unit: "-", Spec: validBoolSpec()}},
				}
				for index, mac := range []string{payload.Mac, "aa:bb:cc:dd:ee:ff", "AA:BB:CC:DD:EE:FF"} {
					payload.Mac = mac
					body, err := json.Marshal(payload)
					Expect(err).ToNot(HaveOccurred())
					recorder := httptest.NewRecorder()
					request := httptest.NewRequest(http.MethodPost, "/admission/register", bytes.NewReader(body))
					request.Header.Set("Content-Type", "application/json")
					router.ServeHTTP(recorder, request)
					if index == 0 {
						Expect(recorder.Code).To(Equal(http.StatusOK))
						var response api.DeviceRegisterRes
						Expect(json.Unmarshal(recorder.Body.Bytes(), &response)).To(Succeed())
						Expect(response.Mac).To(Equal("AA:BB:CC:DD:EE:FF"))
					} else {
						Expect(recorder.Code).To(Equal(http.StatusConflict))
					}
				}
				var stored models.Device
				Expect(collDevices.FindOne(ctx, bson.M{"mac": "AA:BB:CC:DD:EE:FF"}).Decode(&stored)).To(Succeed())
				Expect(stored.Name).To(Equal(stored.Mac))
			})

			It("should return a success", func() {
				By("with an existing profile with a valid apiToken")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				feature := api.FeatureReq{
					Type:   "controller",
					Name:   "test",
					Enable: true,
					Order:  1,
					Unit:   "-",
					Spec:   validBoolSpec(),
				}
				deviceRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     profile.APIToken,
					Features:     []api.FeatureReq{feature},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(deviceRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK), recorder.Body.String())
				var device models.Device
				err = json.Unmarshal(recorder.Body.Bytes(), &device)
				Expect(err).ShouldNot(HaveOccurred())

				Expect([]byte(device.ID.Hex())).To(HaveLen(24))
				Expect([]byte(device.UUID)).To(HaveLen(36))
				Expect(device.Mac).To(Equal(deviceRegisterReq.Mac))
				Expect(device.Manufacturer).To(Equal(deviceRegisterReq.Manufacturer))
				Expect(device.Model).To(Equal(deviceRegisterReq.Model))
				Expect(device.Features).To(HaveLen(len(deviceRegisterReq.Features)))
				for _, featureRes := range device.Features {
					Expect([]byte(featureRes.UUID)).To(HaveLen(36))
					Expect(featureRes.Type).To(Equal(feature.Type))
					Expect(featureRes.Name).To(Equal(feature.Name))
					Expect(featureRes.Enable).To(Equal(feature.Enable))
					Expect(featureRes.Order).To(Equal(feature.Order))
					Expect(featureRes.Unit).To(Equal(feature.Unit))
				}

				By("verifying that Name is initialized to the MAC address in the DB")
				var dbDevice models.Device
				err = collDevices.FindOne(ctx, bson.M{"mac": deviceRegisterReq.Mac}).Decode(&dbDevice)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(dbDevice.Name).To(Equal(deviceRegisterReq.Mac))
			})

			It("should return a 409 if the device is already registered", func() {
				By("with an existing profile with a valid apiToken")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				feature := api.FeatureReq{
					Type:   "controller",
					Name:   "test",
					Enable: true,
					Order:  1,
					Unit:   "-",
					Spec:   validBoolSpec(),
				}
				deviceRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     profile.APIToken,
					Features:     []api.FeatureReq{feature},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(deviceRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var device models.Device
				err = json.Unmarshal(recorder.Body.Bytes(), &device)
				Expect(err).ShouldNot(HaveOccurred())

				Expect([]byte(device.ID.Hex())).To(HaveLen(24))
				Expect([]byte(device.UUID)).To(HaveLen(36))
				Expect(device.Mac).To(Equal(deviceRegisterReq.Mac))
				Expect(device.Manufacturer).To(Equal(deviceRegisterReq.Manufacturer))
				Expect(device.Model).To(Equal(deviceRegisterReq.Model))
				Expect(device.Features).To(HaveLen(len(deviceRegisterReq.Features)))
				for _, featureRes := range device.Features {
					Expect([]byte(featureRes.UUID)).To(HaveLen(36))
					Expect(featureRes.Type).To(Equal(feature.Type))
					Expect(featureRes.Name).To(Equal(feature.Name))
					Expect(featureRes.Enable).To(Equal(feature.Enable))
					Expect(featureRes.Order).To(Equal(feature.Order))
					Expect(featureRes.Unit).To(Equal(feature.Unit))
				}

				var buf2 bytes.Buffer
				err = json.NewEncoder(&buf2).Encode(deviceRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())
				recorder = httptest.NewRecorder()
				req = httptest.NewRequest(http.MethodPost, "/admission/register", &buf2)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusConflict))
				Expect(recorder.Body.String()).To(Equal(`{"message":"Already registered"}`))
			})

			It("enrolls the same MAC independently under a second profile", func() {
				By("with two existing profiles")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())
				otherProfile := profile
				otherProfile.ID = bson.NewObjectID()
				otherProfile.APIToken = uuid.NewString()
				apiTokenHash, err := utils.HashAPIToken(otherProfile.APIToken)
				Expect(err).ToNot(HaveOccurred())
				otherProfile.APITokenHash = apiTokenHash
				otherProfile.APITokenEncrypted, err = utils.EncryptAPIToken(otherProfile.APIToken)
				Expect(err).ShouldNot(HaveOccurred())
				otherProfile.Devices = []bson.ObjectID{}
				err = testutils.InsertOne(ctx, collProfiles, otherProfile)
				Expect(err).ShouldNot(HaveOccurred())

				feature := api.FeatureReq{
					Type:   "controller",
					Name:   "test",
					Enable: true,
					Order:  1,
					Unit:   "-",
					Spec:   validBoolSpec(),
				}
				deviceRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     profile.APIToken,
					Features:     []api.FeatureReq{feature},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(deviceRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var firstEnrollment api.DeviceRegisterRes
				Expect(json.Unmarshal(recorder.Body.Bytes(), &firstEnrollment)).To(Succeed())

				deviceRegisterReq.APIToken = otherProfile.APIToken
				var buf2 bytes.Buffer
				err = json.NewEncoder(&buf2).Encode(deviceRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())
				recorder = httptest.NewRecorder()
				req = httptest.NewRequest(http.MethodPost, "/admission/register", &buf2)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var secondEnrollment api.DeviceRegisterRes
				Expect(json.Unmarshal(recorder.Body.Bytes(), &secondEnrollment)).To(Succeed())
				Expect(secondEnrollment.UUID).NotTo(Equal(firstEnrollment.UUID))
				Expect(secondEnrollment.Features[0].UUID).NotTo(Equal(firstEnrollment.Features[0].UUID))

				var dbOtherProfile models.Profile
				err = collProfiles.FindOne(ctx, bson.M{"_id": otherProfile.ID}).Decode(&dbOtherProfile)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(dbOtherProfile.Devices).To(HaveLen(1))
			})
		})

		When("registering a new sensor", func() {
			It("registers temperatureStatus with its own UUID and integer spec", func() {
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())
				input := api.DeviceRegisterReq{
					Mac: "11:22:33:44:55:66", Manufacturer: "test", Model: "thermocouple-mcp9601", APIToken: profile.APIToken,
					Features: []api.FeatureReq{
						{Type: models.Sensor, Name: "temperature", Enable: true, Order: 1, Unit: "°C", Spec: validTemperatureSpec()},
						{Type: models.Sensor, Name: "temperatureStatus", Enable: true, Order: 2, Unit: "-",
							Spec: api.SpecReq{Format: models.Int, Min: floatPtr(0), Max: floatPtr(5), Step: floatPtr(1)}},
					},
				}
				var body bytes.Buffer
				Expect(json.NewEncoder(&body).Encode(input)).To(Succeed())
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &body)
				req.Header.Set("Content-Type", "application/json")
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK), recorder.Body.String())
				var response api.DeviceRegisterRes
				Expect(json.Unmarshal(recorder.Body.Bytes(), &response)).To(Succeed())
				Expect(response.Features).To(HaveLen(2))
				status := response.Features[1]
				Expect(status.Name).To(Equal("temperatureStatus"))
				Expect(uuid.Validate(status.UUID)).To(Succeed())
				Expect(status.UUID).NotTo(Equal(response.Features[0].UUID))
				Expect(status.Spec.Format).To(Equal(models.Int))
				Expect(*status.Spec.Min).To(Equal(float64(0)))
				Expect(*status.Spec.Max).To(Equal(float64(5)))
				Expect(*status.Spec.Step).To(Equal(float64(1)))
				var stored models.Device
				Expect(collDevices.FindOne(ctx, bson.M{"uuid": response.UUID}).Decode(&stored)).To(Succeed())
				Expect(stored.Features[1]).To(Equal(status))
			})

			It("should return a success", func() {
				By("with an existing profile with a valid apiToken")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				feature := api.FeatureReq{
					Type:   "sensor",
					Name:   "temperature",
					Enable: true,
					Order:  1,
					Unit:   "°C",
					Spec:   validTemperatureSpec(),
				}
				sensorRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     profile.APIToken,
					Features:     []api.FeatureReq{feature},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(sensorRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var device models.Device
				err = json.Unmarshal(recorder.Body.Bytes(), &device)
				Expect(err).ShouldNot(HaveOccurred())

				Expect([]byte(device.ID.Hex())).To(HaveLen(24))
				Expect([]byte(device.UUID)).To(HaveLen(36))
				Expect(device.Mac).To(Equal(sensorRegisterReq.Mac))
				Expect(device.Manufacturer).To(Equal(sensorRegisterReq.Manufacturer))
				Expect(device.Model).To(Equal(sensorRegisterReq.Model))
				Expect(device.Features).To(HaveLen(len(sensorRegisterReq.Features)))
				for _, featureRes := range device.Features {
					Expect([]byte(featureRes.UUID)).To(HaveLen(36))
					Expect(featureRes.Type).To(Equal(feature.Type))
					Expect(featureRes.Name).To(Equal(feature.Name))
					Expect(featureRes.Enable).To(Equal(feature.Enable))
					Expect(featureRes.Order).To(Equal(feature.Order))
					Expect(featureRes.Unit).To(Equal(feature.Unit))
				}

				By("verifying that Name is initialized to the MAC address in the DB")
				var dbDevice models.Device
				err = collDevices.FindOne(ctx, bson.M{"mac": sensorRegisterReq.Mac}).Decode(&dbDevice)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(dbDevice.Name).To(Equal(sensorRegisterReq.Mac))
			})

			It("should return a 409 if the sensor is already registered", func() {
				By("with an existing profile with a valid apiToken")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				feature := api.FeatureReq{
					Type:   "sensor",
					Name:   "temperature",
					Enable: true,
					Order:  1,
					Unit:   "°C",
					Spec:   validTemperatureSpec(),
				}
				sensorRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     profile.APIToken,
					Features:     []api.FeatureReq{feature},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(sensorRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var device models.Device
				err = json.Unmarshal(recorder.Body.Bytes(), &device)
				Expect(err).ShouldNot(HaveOccurred())

				Expect([]byte(device.ID.Hex())).To(HaveLen(24))
				Expect([]byte(device.UUID)).To(HaveLen(36))
				Expect(device.Mac).To(Equal(sensorRegisterReq.Mac))
				Expect(device.Manufacturer).To(Equal(sensorRegisterReq.Manufacturer))
				Expect(device.Model).To(Equal(sensorRegisterReq.Model))
				Expect(device.Features).To(HaveLen(len(sensorRegisterReq.Features)))
				for _, featureRes := range device.Features {
					Expect([]byte(featureRes.UUID)).To(HaveLen(36))
					Expect(featureRes.Type).To(Equal(feature.Type))
					Expect(featureRes.Name).To(Equal(feature.Name))
					Expect(featureRes.Enable).To(Equal(feature.Enable))
					Expect(featureRes.Order).To(Equal(feature.Order))
					Expect(featureRes.Unit).To(Equal(feature.Unit))
				}

				var buf2 bytes.Buffer
				err = json.NewEncoder(&buf2).Encode(sensorRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())
				recorder = httptest.NewRecorder()
				req = httptest.NewRequest(http.MethodPost, "/admission/register", &buf2)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusConflict))
				Expect(recorder.Body.String()).To(Equal(`{"message":"Already registered"}`))
			})
		})

		When("registering a new hybrid device (device + sensor)", func() {
			It("should return a success", func() {
				By("with an existing profile with a valid apiToken")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				featureSensor := api.FeatureReq{
					Type:   "sensor",
					Name:   "temperature",
					Enable: true,
					Order:  1,
					Unit:   "°C",
					Spec:   validTemperatureSpec(),
				}
				featureDevice := api.FeatureReq{
					Type:   "controller",
					Name:   "setpoint", // setpoint of a thermostat
					Enable: true,
					Order:  2,
					Unit:   "-",
					Spec:   validBoolSpec(),
				}
				hybridRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     profile.APIToken,
					Features:     []api.FeatureReq{featureSensor, featureDevice},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(hybridRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var device models.Device
				err = json.Unmarshal(recorder.Body.Bytes(), &device)
				Expect(err).ShouldNot(HaveOccurred())

				Expect([]byte(device.ID.Hex())).To(HaveLen(24))
				Expect([]byte(device.UUID)).To(HaveLen(36))
				Expect(device.Mac).To(Equal(hybridRegisterReq.Mac))
				Expect(device.Manufacturer).To(Equal(hybridRegisterReq.Manufacturer))
				Expect(device.Model).To(Equal(hybridRegisterReq.Model))
				Expect(device.Features).To(HaveLen(len(hybridRegisterReq.Features)))
				for _, featureRes := range device.Features {
					if featureRes.Type == "controller" {
						Expect([]byte(featureRes.UUID)).To(HaveLen(36))
						Expect(featureRes.Type).To(Equal(featureDevice.Type))
						Expect(featureRes.Name).To(Equal(featureDevice.Name))
						Expect(featureRes.Enable).To(Equal(featureDevice.Enable))
						Expect(featureRes.Order).To(Equal(featureDevice.Order))
						Expect(featureRes.Unit).To(Equal(featureDevice.Unit))
					} else if featureRes.Type == "sensor" {
						Expect([]byte(featureRes.UUID)).To(HaveLen(36))
						Expect(featureRes.Type).To(Equal(featureSensor.Type))
						Expect(featureRes.Name).To(Equal(featureSensor.Name))
						Expect(featureRes.Enable).To(Equal(featureSensor.Enable))
						Expect(featureRes.Order).To(Equal(featureSensor.Order))
						Expect(featureRes.Unit).To(Equal(featureSensor.Unit))
					}
				}

				By("verifying that Name is initialized to the MAC address in the DB")
				var dbDevice models.Device
				err = collDevices.FindOne(ctx, bson.M{"mac": hybridRegisterReq.Mac}).Decode(&dbDevice)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(dbDevice.Name).To(Equal(hybridRegisterReq.Mac))
			})

			It("should return a 409 if the hybrid device is already registered", func() {
				By("with an existing profile with a valid apiToken")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				featureSensor := api.FeatureReq{
					Type:   "sensor",
					Name:   "temperature",
					Enable: true,
					Order:  1,
					Unit:   "°C",
					Spec:   validTemperatureSpec(),
				}
				featureDevice := api.FeatureReq{
					Type:   "controller",
					Name:   "setpoint", // setpoint of a thermostat
					Enable: true,
					Order:  2,
					Unit:   "-",
					Spec:   validBoolSpec(),
				}
				hybridRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     profile.APIToken,
					Features:     []api.FeatureReq{featureSensor, featureDevice},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(hybridRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var device models.Device
				err = json.Unmarshal(recorder.Body.Bytes(), &device)
				Expect(err).ShouldNot(HaveOccurred())

				Expect([]byte(device.ID.Hex())).To(HaveLen(24))
				Expect([]byte(device.UUID)).To(HaveLen(36))
				Expect(device.Mac).To(Equal(hybridRegisterReq.Mac))
				Expect(device.Manufacturer).To(Equal(hybridRegisterReq.Manufacturer))
				Expect(device.Model).To(Equal(hybridRegisterReq.Model))
				Expect(device.Features).To(HaveLen(len(hybridRegisterReq.Features)))
				for _, featureRes := range device.Features {
					if featureRes.Type == "controller" {
						Expect([]byte(featureRes.UUID)).To(HaveLen(36))
						Expect(featureRes.Type).To(Equal(featureDevice.Type))
						Expect(featureRes.Name).To(Equal(featureDevice.Name))
						Expect(featureRes.Enable).To(Equal(featureDevice.Enable))
						Expect(featureRes.Order).To(Equal(featureDevice.Order))
						Expect(featureRes.Unit).To(Equal(featureDevice.Unit))
					} else if featureRes.Type == "sensor" {
						Expect([]byte(featureRes.UUID)).To(HaveLen(36))
						Expect(featureRes.Type).To(Equal(featureSensor.Type))
						Expect(featureRes.Name).To(Equal(featureSensor.Name))
						Expect(featureRes.Enable).To(Equal(featureSensor.Enable))
						Expect(featureRes.Order).To(Equal(featureSensor.Order))
						Expect(featureRes.Unit).To(Equal(featureSensor.Unit))
					}
				}

				var buf2 bytes.Buffer
				err = json.NewEncoder(&buf2).Encode(hybridRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())
				recorder = httptest.NewRecorder()
				req = httptest.NewRequest(http.MethodPost, "/admission/register", &buf2)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusConflict))
				Expect(recorder.Body.String()).To(Equal(`{"message":"Already registered"}`))
			})
		})

		When("registering a thermostat", func() {
			It("should register without a mode sensor feature", func() {
				By("with an existing profile with a valid apiToken")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				temperatureLabel := "RoomTemperature"
				temperatureChannel := "roomTemperature"
				features := []api.FeatureReq{
					{
						Type:   "controller",
						Name:   "setpoint",
						Enable: true,
						Order:  1,
						Unit:   "°C",
						Spec: api.SpecReq{
							Format: models.Float,
							Min:    floatPtr(10),
							Max:    floatPtr(30),
							Step:   floatPtr(0.5),
						},
					},
					{
						Type:   "controller",
						Name:   "tolerance",
						Enable: true,
						Order:  2,
						Unit:   "°C",
						Spec: api.SpecReq{
							Format: models.Float,
							Min:    floatPtr(0),
							Max:    floatPtr(10),
							Step:   floatPtr(0.5),
						},
					},
					{
						Type:        "sensor",
						Name:        "temperature",
						DisplayName: &temperatureLabel,
						Channel:     &temperatureChannel,
						Enable:      true,
						Order:       3,
						Unit:        "°C",
						Spec:        validTemperatureSpec(),
					},
					{
						Type:    "sensor",
						Name:    "online",
						Channel: &onlineChannel,
						Enable:  true,
						Order:   4,
						Unit:    "-",
						Spec:    validBoolSpec(),
					},
				}
				thermostatRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "ks89",
					Model:        "thermostat",
					APIToken:     profile.APIToken,
					Features:     features,
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(thermostatRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))

				var device models.Device
				err = json.Unmarshal(recorder.Body.Bytes(), &device)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(device.Features).To(HaveLen(len(features)))
				Expect(device.Features).NotTo(ContainElement(HaveField("Name", "mode")))
				Expect(device.Features).To(ContainElement(SatisfyAll(HaveField("Name", "temperature"), HaveField("DisplayName", temperatureLabel), HaveField("Channel", HaveValue(Equal(temperatureChannel))))))
				Expect(device.Features).To(ContainElement(SatisfyAll(HaveField("Name", "setpoint"), HaveField("DisplayName", "setpoint"))))

				var stored models.Device
				Expect(collDevices.FindOne(ctx, bson.M{"uuid": device.UUID}).Decode(&stored)).To(Succeed())
				Expect(stored.Features).To(Equal(device.Features))
			})

			It("should admit the mode sensor feature", func() {
				By("with an existing profile with a valid apiToken")
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				features := []api.FeatureReq{
					{
						Type:   "controller",
						Name:   "setpoint",
						Enable: true,
						Order:  1,
						Unit:   "°C",
						Spec: api.SpecReq{
							Format: models.Float,
							Min:    floatPtr(10),
							Max:    floatPtr(30),
							Step:   floatPtr(0.5),
						},
					},
					{
						Type:   "controller",
						Name:   "tolerance",
						Enable: true,
						Order:  2,
						Unit:   "°C",
						Spec: api.SpecReq{
							Format: models.Float,
							Min:    floatPtr(0),
							Max:    floatPtr(10),
							Step:   floatPtr(0.5),
						},
					},
					{
						Type:   "sensor",
						Name:   "temperature",
						Enable: true,
						Order:  3,
						Unit:   "°C",
						Spec:   validTemperatureSpec(),
					},
					{
						Type:   "sensor",
						Name:   "mode",
						Enable: true,
						Order:  4,
						Unit:   "-",
						Spec:   validThermostatModeSpec(),
					},
					{
						Type:    "sensor",
						Name:    "online",
						Channel: &onlineChannel,
						Enable:  true,
						Order:   5,
						Unit:    "-",
						Spec:    validBoolSpec(),
					},
				}
				thermostatRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "ks89",
					Model:        "thermostat",
					APIToken:     profile.APIToken,
					Features:     features,
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(thermostatRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))

				var device models.Device
				err = json.Unmarshal(recorder.Body.Bytes(), &device)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(device.Features).To(HaveLen(len(features)))

				var modeFeature *models.Feature
				for i := range device.Features {
					if device.Features[i].Name == "mode" {
						modeFeature = &device.Features[i]
						break
					}
				}
				Expect(modeFeature).NotTo(BeNil())
				Expect(modeFeature.Type).To(Equal(models.Sensor))
				Expect(modeFeature.Enable).To(BeTrue())
				Expect(modeFeature.Order).To(Equal(4))
				Expect(modeFeature.Unit).To(Equal("-"))
				Expect(modeFeature.Spec.Format).To(Equal(models.Float))
				Expect(*modeFeature.Spec.Min).To(Equal(-1.0))
				Expect(*modeFeature.Spec.Max).To(Equal(2.0))
				Expect(*modeFeature.Spec.Step).To(Equal(1.0))
			})
		})

		When("you pass bad inputs", func() {
			It("should return an error, if body is missing", func() {
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())
				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", nil)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"invalid request payload"}`))
			})

			It("should return an error, if body is not valid", func() {
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				feature := api.FeatureReq{
					Type:   "unknowntype", // not valid, because must be either 'controller' or 'sensor'
					Name:   "",            // not valid, because 2 <= length <= 20
					Enable: true,
					Order:  0,  // not valid, because must be >= 1
					Unit:   "", // not valid, because 1 <= length <= 10
					Spec:   validBoolSpec(),
				}
				deviceRegisterReq := api.DeviceRegisterReq{
					Mac:          "1234", // not valid, because must be a MAC
					Manufacturer: "",     // not valid, because 3 <= length <= 50
					Model:        "",     // not valid, because 3 <= length <= 20
					APIToken:     "1234", // not valid, because must be an UUIDv4
					Features:     []api.FeatureReq{feature},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(deviceRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"invalid request body, these fields are not valid: mac manufacturer model apitoken type name order unit"}`))
			})

			It("should reject registration requests with more than 16 features", func() {
				features := make([]api.FeatureReq, 17)
				for i := range features {
					features[i] = api.FeatureReq{
						Type:   "sensor",
						Name:   fmt.Sprintf("sensor%d", i+1),
						Enable: true,
						Order:  i + 1,
						Unit:   "-",
						Spec:   validBoolSpec(),
					}
				}
				deviceRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     uuid.NewString(),
					Features:     features,
				}
				var buf bytes.Buffer
				err := json.NewEncoder(&buf).Encode(deviceRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"invalid request body, these fields are not valid: features"}`))
			})

			It("should return an error, if apiToken doesn't exist", func() {
				err := testutils.InsertOne(ctx, collProfiles, profile)
				Expect(err).ShouldNot(HaveOccurred())

				unknownAPIToken := uuid.NewString()
				feature := api.FeatureReq{
					Type:   "controller",
					Name:   "test",
					Enable: true,
					Order:  1,
					Unit:   "-",
					Spec:   validBoolSpec(),
				}
				deviceRegisterReq := api.DeviceRegisterReq{
					Mac:          "11:22:33:44:55:66",
					Manufacturer: "test",
					Model:        "test-model",
					APIToken:     unknownAPIToken,
					Features:     []api.FeatureReq{feature},
				}
				var buf bytes.Buffer
				err = json.NewEncoder(&buf).Encode(deviceRegisterReq)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/admission/register", &buf)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"cannot register, profile token missing or not valid"}`))
			})
		})
	})
})
