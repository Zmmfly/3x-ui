package controller

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/nodeegress"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

func saveNodeClientEgress(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<20)
	var policy nodeegress.Policy
	if err := c.ShouldBindJSON(&policy); err != nil || !policy.Valid() {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	jsonMsg(c, "", service.SaveNodeClientEgress(policy))
}
