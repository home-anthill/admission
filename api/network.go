package api

import (
	"admission/db"
	"admission/models"
	"admission/utils"
	"errors"
	"net/http"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"
)

var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

type DeviceNetwork struct {
	devices  *mongo.Collection
	profiles *mongo.Collection
	validate *validator.Validate
	logger   *zap.SugaredLogger
}

func NewDeviceNetwork(logger *zap.SugaredLogger, client *mongo.Client, validate *validator.Validate) *DeviceNetwork {
	collections := db.GetCollections(client)
	return &DeviceNetwork{devices: collections.Devices, profiles: collections.Profiles, validate: validate, logger: logger}
}

func (h *DeviceNetwork) Patch(c *gin.Context) {
	uuid := c.Param("deviceUuid")
	if err := h.validate.Var(uuid, "required,uuid4"); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid device UUID"})
		return
	}

	scheme, token, hasToken := strings.Cut(c.GetHeader("Authorization"), " ")
	if !hasToken || !strings.EqualFold(scheme, "Bearer") || h.validate.Var(token, "required,uuid4") != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid API token"})
		return
	}
	tokenHash, err := utils.HashAPIToken(token)
	if err != nil {
		h.logger.Error("Device network update: cannot hash API token")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot update device network"})
		return
	}

	ctx := c.Request.Context()
	var profile models.Profile
	err = h.profiles.FindOne(ctx, bson.M{"apiTokenHash": tokenHash}).Decode(&profile)
	if errors.Is(err, mongo.ErrNoDocuments) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid API token"})
		return
	}
	if err != nil {
		h.logger.Errorf("Device network update: profile lookup failed: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot update device network"})
		return
	}

	var input struct {
		LANIP *string `json:"lanIp"`
	}
	if bindErr := c.ShouldBindJSON(&input); bindErr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid network update"})
		return
	}

	addresses := bson.M{}
	timestamps := bson.M{}
	if input.LANIP != nil {
		ip, parseErr := netip.ParseAddr(*input.LANIP)
		if parseErr != nil || ip.Zone() != "" || !(ip.Unmap().IsGlobalUnicast() || ip.IsLinkLocalUnicast()) || ip.Unmap().IsLoopback() {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid LAN IP"})
			return
		}
		addresses["lanIp"] = ip.Unmap().String()
		timestamps["lanIpUpdatedAt"] = true
	}

	if publicIP, ok := publicSourceIP(c.ClientIP()); ok {
		addresses["publicIp"] = publicIP
		timestamps["publicIpUpdatedAt"] = true
	}

	filter := bson.M{"uuid": uuid, "_id": bson.M{"$in": profile.Devices}}
	if len(addresses) == 0 {
		err = h.devices.FindOne(ctx, filter).Err()
	} else {
		var result *mongo.UpdateResult
		result, err = h.devices.UpdateOne(ctx, filter, bson.M{"$set": addresses, "$currentDate": timestamps})
		if err == nil && result.MatchedCount == 0 {
			err = mongo.ErrNoDocuments
		}
	}
	if errors.Is(err, mongo.ErrNoDocuments) {
		c.JSON(http.StatusNotFound, gin.H{"error": "device not found"})
		return
	}
	if err != nil {
		h.logger.Errorf("Device network update: device lookup or update failed: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot update device network"})
		return
	}
	c.Status(http.StatusNoContent)
}

func publicSourceIP(source string) (string, bool) {
	ip, err := netip.ParseAddr(source)
	if err != nil || ip.Zone() != "" {
		return "", false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || sharedAddressSpace.Contains(ip) {
		return "", false
	}
	return ip.String(), true
}
