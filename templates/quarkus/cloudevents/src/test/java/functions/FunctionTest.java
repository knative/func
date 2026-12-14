package functions;

import java.nio.charset.StandardCharsets;

import io.quarkus.funqy.knative.events.CloudEventBuilder;
import io.quarkus.test.junit.QuarkusTest;
import io.restassured.RestAssured;
import io.restassured.config.EncoderConfig;
import io.restassured.specification.RequestSpecification;
import org.junit.jupiter.api.Assertions;
import org.junit.jupiter.api.Test;

import static org.hamcrest.Matchers.equalTo;
import static org.hamcrest.Matchers.notNullValue;

@QuarkusTest
public class FunctionTest {

    @Test
    void testFunction() {
        byte[] data = "{\"message\": \"Hello!\"}".getBytes(StandardCharsets.UTF_8);
        Output output = (new Function()).function(CloudEventBuilder.create().build(data)).data();
        Assertions.assertEquals("OK", output.getMessage());
    }

    @Test
    public void testFunctionIntegration() {
        RestAssured.given().contentType("application/json")
                .body("{\"message\": \"Hello!\"}")
                .header("ce-id", "42")
                .header("ce-specversion", "1.0")
                .post("/")
                .then().statusCode(200)
                .header("ce-id", notNullValue())
                .header("ce-specversion", equalTo("1.0"))
                .header("ce-source", equalTo("function"))
                .header("ce-type", equalTo("function.output"))
                .body("message", equalTo("OK"));
    }

    // A plain Kafka record whose data is neither JSON nor UTF-8.
    @Test
    public void testFunctionKafkaRecord() {
        kafkaRecordRequest()
                .body(new byte[] {'n', 'o', 't', ' ', 'J', 'S', 'O', 'N', 0, (byte) 0xff})
                .post("/")
                .then().statusCode(200)
                .body("message", equalTo("OK"));
    }

    // A Kafka record with an empty value, such as a tombstone, arrives without a body.
    @Test
    public void testFunctionKafkaTombstone() {
        kafkaRecordRequest()
                .post("/")
                .then().statusCode(200)
                .body("message", equalTo("OK"));
    }

    // A request as the Kafka runtime sends it for a plain Kafka record: binary
    // mode, with the content type sent as is, without "; charset=...".
    private static RequestSpecification kafkaRecordRequest() {
        return RestAssured.given()
                .config(RestAssured.config().encoderConfig(EncoderConfig.encoderConfig()
                        .appendDefaultContentCharsetToContentTypeIfUndefined(false)))
                .contentType("application/octet-stream")
                .header("ce-id", "partition:0/offset:42")
                .header("ce-specversion", "1.0")
                .header("ce-source", "kafka://kafka-bootstrap.kafka:9092/topic")
                .header("ce-type", "dev.knative.kafka.event");
    }

}
