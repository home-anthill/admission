package integration_tests

import (
	"admission/db"
	"admission/initialization"
	"admission/utils"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var _ = Describe("Device network updates", func() {
	It("checks device ownership and updates only addresses available in the request", func(ctx SpecContext) {
		_, router, client, err := initialization.Start()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Disconnect)
		Expect(router.SetTrustedProxies([]string{"10.4.0.2"})).To(Succeed())

		collections := db.GetCollections(client)
		deviceID, profileID := bson.NewObjectID(), bson.NewObjectID()
		deviceUUID, token := uuid.NewString(), uuid.NewString()
		tokenHash, err := utils.HashAPIToken(token)
		Expect(err).NotTo(HaveOccurred())
		_, err = collections.Profiles.InsertOne(ctx, bson.M{
			"_id": profileID, "apiTokenHash": tokenHash, "devices": []bson.ObjectID{deviceID},
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) {
			_, deleteErr := collections.Profiles.DeleteOne(ctx, bson.M{"_id": profileID})
			Expect(deleteErr).NotTo(HaveOccurred())
		})

		originalDate := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		_, err = collections.Devices.InsertOne(ctx, bson.M{
			"_id": deviceID, "uuid": deviceUUID, "mac": deviceUUID,
			"publicIp": "8.8.8.8", "publicIpUpdatedAt": originalDate,
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) {
			_, deleteErr := collections.Devices.DeleteOne(ctx, bson.M{"_id": deviceID})
			Expect(deleteErr).NotTo(HaveOccurred())
		})

		patch := func(target, peer, body string) int {
			req := httptest.NewRequest(http.MethodPatch, "/admission/devices/"+target+"/network", strings.NewReader(body))
			req.RemoteAddr = peer
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Forwarded-For", "1.1.1.1")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			return response.Code
		}
		Expect(patch(deviceUUID, "10.4.0.2:3000", `{}`)).To(Equal(http.StatusUnauthorized))
		Expect(patch(deviceUUID, "10.4.0.2:3000", `{"apiToken":"invalid"}`)).To(Equal(http.StatusUnauthorized))
		Expect(patch(deviceUUID, "10.4.0.2:3000", fmt.Sprintf(`{"apiToken":%q}`, uuid.NewString()))).To(Equal(http.StatusUnauthorized))
		Expect(patch(uuid.NewString(), "10.4.0.2:3000", fmt.Sprintf(`{"apiToken":%q}`, token))).To(Equal(http.StatusNotFound))
		Expect(patch(deviceUUID, "10.4.0.9:3000", fmt.Sprintf(`{"apiToken":%q,"lanIp":"192.168.1.20"}`, token))).To(Equal(http.StatusNoContent))

		var device struct {
			LANIP             string    `bson:"lanIp"`
			LANIPUpdatedAt    time.Time `bson:"lanIpUpdatedAt"`
			PublicIP          string    `bson:"publicIp"`
			PublicIPUpdatedAt time.Time `bson:"publicIpUpdatedAt"`
		}
		Expect(collections.Devices.FindOne(ctx, bson.M{"_id": deviceID}).Decode(&device)).To(Succeed())
		Expect(device.LANIP).To(Equal("192.168.1.20"))
		Expect(device.LANIPUpdatedAt).To(BeTemporally(">", originalDate))
		Expect(device.PublicIP).To(Equal("8.8.8.8"))
		Expect(device.PublicIPUpdatedAt).To(BeTemporally("==", originalDate))

		lanUpdatedAt := device.LANIPUpdatedAt
		Expect(patch(deviceUUID, "10.4.0.2:3000", fmt.Sprintf(`{"apiToken":%q}`, token))).To(Equal(http.StatusNoContent))
		Expect(collections.Devices.FindOne(ctx, bson.M{"_id": deviceID}).Decode(&device)).To(Succeed())
		Expect(device.PublicIP).To(Equal("1.1.1.1"))
		Expect(device.PublicIPUpdatedAt).To(BeTemporally(">", originalDate))
		Expect(device.LANIP).To(Equal("192.168.1.20"))
		Expect(device.LANIPUpdatedAt).To(BeTemporally("==", lanUpdatedAt))
	})
})
