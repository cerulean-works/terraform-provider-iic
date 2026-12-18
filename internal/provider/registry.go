package provider

import (
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// dataSourceFactories registers every data source.
var dataSourceFactories = []func() datasource.DataSource{
	NewFlavorDataSource,
	NewNetworkDataSource,
	NewKeypairDataSource,
	NewImageDataSource,
}

// resourceFactories registers every resource. Add new resources here, one
// per line. See CONTRIBUTING.md.
var resourceFactories = []func() resource.Resource{
	NewServerResource,                // iic_server                   resource_server.go
	NewSecurityGroupResource,         // iic_security_group           resource_security_group.go
	NewSecurityGroupRuleResource,     // iic_security_group_rule      resource_security_group_rule.go
	NewFloatingIPResource,            // iic_floating_ip              resource_floating_ip.go
	NewFloatingIPAssociationResource, // iic_floating_ip_association  resource_floating_ip_association.go
	NewVolumeResource,                // iic_volume                   resource_volume.go
	NewVolumeAttachmentResource,      // iic_volume_attachment        resource_volume_attachment.go
}
