package functions;

import java.nio.charset.StandardCharsets;

import io.quarkus.funqy.knative.events.CloudEventBuilder;
import io.quarkus.test.junit.QuarkusTest;
import io.restassured.RestAssured;
import io.restassured.config.EncoderConfig;
import org.junit.jupiter.api.Assertions;
import org.junit.jupiter.api.Test;

import static org.hamcrest.Matchers.equalTo;
import static org.hamcrest.Matchers.notNullValue;

@QuarkusTest
public class FunctionTest {

    @Test
    void testFunction() {
        byte[] data = "Hello!".getBytes(StandardCharsets.UTF_8);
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

    // A plain Kafka record, as the Kafka runtime sidecar delivers it: binary
    // mode, application/octet-stream, data that is neither JSON nor UTF-8.
    @Test
    public void testFunctionKafkaRecord() {
        byte[] data = {'n', 'o', 't', ' ', 'J', 'S', 'O', 'N', 0, (byte) 0xff};
        RestAssured.given()
                // send the content type as is, without "; charset=..."
                .config(RestAssured.config().encoderConfig(EncoderConfig.encoderConfig()
                        .appendDefaultContentCharsetToContentTypeIfUndefined(false)))
                .contentType("application/octet-stream")
                .body(data)
                .header("ce-id", "partition:0/offset:42")
                .header("ce-specversion", "1.0")
                .header("ce-source", "kafka://kafka-bootstrap.kafka:9092/topic")
                .header("ce-type", "dev.knative.kafka.event")
                .post("/")
                .then().statusCode(200)
                .body("message", equalTo("OK"));
    }

}
