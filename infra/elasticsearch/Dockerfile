# Elasticsearch 8 single node with the IK Chinese analyzer (architecture doc: ES + IK). Security is off for dev only.
FROM docker.elastic.co/elasticsearch/elasticsearch:8.15.3
# The plugin version must equal the Elasticsearch version.
RUN bin/elasticsearch-plugin install --batch https://get.infini.cloud/elasticsearch/analysis-ik/8.15.3
