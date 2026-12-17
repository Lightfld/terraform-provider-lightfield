resource "lightfield_object_definition" "project" {
  slug           = "project"
  label_singular = "Project"
  label_plural   = "Projects"
}

# Forward Contact activity to project records.
resource "lightfield_relationship_definition" "project_contacts" {
  object_type             = lightfield_object_definition.project.slug
  key                     = "contacts"
  label                   = "Contacts"
  cardinality             = "HAS_MANY"
  related_object_type     = "$contact"
  inverse_label           = "Projects"
  inverse_cardinality     = "HAS_MANY"
  forward_synced_activity = true
}

# Match each field’s stored label and description.
resource "lightfield_attribute_definition" "project_last_interaction" {
  object_type = lightfield_object_definition.project.slug
  key         = "$lastInteractionAt"
  label       = "Last interaction"
  value_type  = "DATETIME"
}

resource "lightfield_attribute_definition" "project_next_interaction" {
  object_type = lightfield_object_definition.project.slug
  key         = "$nextInteractionAt"
  label       = "Next interaction"
  value_type  = "DATETIME"
}

resource "lightfield_attribute_definition" "project_interaction_count" {
  object_type = lightfield_object_definition.project.slug
  key         = "$interactionCount"
  label       = "Interaction count"
  value_type  = "NUMBER"
}
